package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"xgj-maiqy-bridge/internal/config"
	"xgj-maiqy-bridge/internal/notify"
	"xgj-maiqy-bridge/internal/service"
	"xgj-maiqy-bridge/internal/store"
	"xgj-maiqy-bridge/internal/upstream"
	"xgj-maiqy-bridge/internal/xgj"
)

func main() {
	hc := flag.Bool("healthcheck", false, "执行本地健康检查后退出（供 Docker HEALTHCHECK 使用）")
	flag.Parse()

	cfg := config.Load()
	if *hc {
		if err := runHealthcheck(cfg.ListenAddr); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	st, err := store.Open(cfg.DataFile)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}

	client := xgj.NewClient(cfg.XgjBaseURL, cfg.XgjAppKey, cfg.XgjAppSecret, cfg.XgjSellerID)
	warnConfig(cfg, client)

	var up upstream.Adapter
	var maiqy *upstream.Maiqy
	switch cfg.Upstream {
	case "maiqy":
		maiqy = upstream.NewMaiqy(cfg.MaiqyBaseURL, cfg.MaiqyAppID, cfg.MaiqyAPIKey, cfg.MaiqyCloseCallbackURL)
		up = maiqy
	default:
		up = upstream.NewMock()
	}

	svc := &service.RefundService{
		Xgj:                    client,
		Upstream:               up,
		Store:                  st,
		Notifier:               notify.New(cfg.NotifyWebhook, cfg.NotifyKind),
		AutoRefund:             cfg.AutoRefundEnabled,
		TryCancelAfterShip:     cfg.TryCancelAfterShip,
		AutoRefuseOnCancelFail: cfg.AutoRefuseOnCancelFail,
		RefuseReason:           cfg.XgjRefuseReason,
		RefuseExplain:          cfg.XgjRefuseExplain,
		RetryMax:               cfg.RetryMax,
		RetryInterval:          cfg.RetryInterval,
	}
	svc.ResumePending(context.Background())

	var bgWG sync.WaitGroup

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /webhook/xgj/order", xgjPushHandler(cfg, svc, &bgWG))
	if maiqy != nil {
		mux.HandleFunc("POST /webhook/maiqy/order", maiqyCallbackHandler(maiqy, svc, false, &bgWG))
		mux.HandleFunc("POST /webhook/maiqy/close", maiqyCallbackHandler(maiqy, svc, true, &bgWG))
	}

	srv := &http.Server{Addr: cfg.ListenAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Printf("listening on %s (upstream=%s, auto_refund=%v, try_cancel_after_ship=%v, auto_refuse=%v, verify_push=%v)",
			cfg.ListenAddr, up.Name(), cfg.AutoRefundEnabled, cfg.TryCancelAfterShip, cfg.AutoRefuseOnCancelFail, cfg.XgjVerifyPush)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	log.Println("shutting down...")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("http shutdown: %v", err)
	}

	done := make(chan struct{})
	go func() {
		bgWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		log.Println("shutdown timeout waiting background tasks")
	}
}

func warnConfig(cfg *config.Config, client *xgj.Client) {
	if cfg.Upstream == "maiqy" && (cfg.MaiqyBaseURL == "" || cfg.MaiqyAppID == "" || cfg.MaiqyAPIKey == "") {
		log.Println("[warn] UPSTREAM=maiqy 但 MAIQY_BASE_URL / MAIQY_APPID / MAIQY_APIKEY 未配置完整")
	}
	if cfg.AutoRefundEnabled && !client.HasCredentials() {
		log.Println("[warn] AUTO_REFUND_ENABLED=true 但未配置闲管家 XGJ_APP_KEY / XGJ_APP_SECRET")
	}
}

func healthcheckURL(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return "http://127.0.0.1:8080/healthz"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if port == "" {
		port = "8080"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

func runHealthcheck(listenAddr string) error {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(healthcheckURL(listenAddr))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != "ok" {
		return fmt.Errorf("unexpected healthcheck response: http=%d body=%q", resp.StatusCode, body)
	}
	return nil
}

func writeXgjResp(w http.ResponseWriter, status int, result, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(xgj.PushResp{Result: result, Msg: msg})
}

// xgjPushHandler 接收闲管家订单推送：验签 → 解析 → 立即应答 → 后台处理。
func xgjPushHandler(cfg *config.Config, svc *service.RefundService, bgWG *sync.WaitGroup) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeXgjResp(w, http.StatusBadRequest, "fail", "读取报文失败")
			return
		}

		if cfg.XgjVerifyPush {
			q := r.URL.Query()
			if cfg.XgjAppKey != "" && q.Get("appid") != cfg.XgjAppKey {
				writeXgjResp(w, http.StatusUnauthorized, "fail", "appid不匹配")
				return
			}
			ts, err := strconv.ParseInt(q.Get("timestamp"), 10, 64)
			if err != nil {
				writeXgjResp(w, http.StatusUnauthorized, "fail", "时间戳无效")
				return
			}
			if d := time.Since(time.Unix(ts, 0)); d > 5*time.Minute || d < -5*time.Minute {
				writeXgjResp(w, http.StatusUnauthorized, "fail", "时间戳已过期")
				return
			}
			if !xgj.VerifySign(cfg.XgjAppKey, cfg.XgjAppSecret, body, ts, q.Get("sign")) {
				writeXgjResp(w, http.StatusUnauthorized, "fail", "签名校验失败")
				return
			}
		}

		var p xgj.PushPayload
		if err := json.Unmarshal(body, &p); err != nil || p.OrderNo == "" {
			log.Printf("[xgj push] bad payload: %s", body)
			writeXgjResp(w, http.StatusBadRequest, "fail", "报文格式错误")
			return
		}
		p.Raw = body

		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			svc.HandlePush(context.Background(), p)
		}()

		writeXgjResp(w, http.StatusOK, "success", "接收成功")
	}
}

// maiqyCallbackHandler 接收卡速售订单/撤单回调：验签 → 返回 "ok" → 重新判断或立即处理撤单失败。
func maiqyCallbackHandler(m *upstream.Maiqy, svc *service.RefundService, isClose bool, bgWG *sync.WaitGroup) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		params, err := parseCallbackParams(r)
		if err != nil {
			log.Printf("[maiqy cb] parse: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if !m.VerifyCallback(params) {
			log.Printf("[maiqy cb] bad sign: %v", params)
			http.Error(w, "bad sign", http.StatusUnauthorized)
			return
		}
		orderNo := fmt.Sprint(params["external_orderno"])
		log.Printf("[maiqy cb] %s %s ordersn=%v status=%v close_status=%v back=%v hints=%v",
			r.URL.Path, orderNo, params["ordersn"], params["status"], params["close_status"],
			params["has_back_money"], params["recharge_hints"])

		if orderNo != "" && orderNo != "<nil>" {
			bgWG.Add(1)
			go func() {
				defer bgWG.Done()
				if isClose {
					svc.HandleCloseCallback(context.Background(), orderNo, fmt.Sprint(params["close_status"]), fmt.Sprint(params["recharge_hints"]))
				} else {
					svc.Recheck(context.Background(), upstream.BaseOrderNo(orderNo))
				}
			}()
		}
		w.Write([]byte("ok"))
	}
}

// parseCallbackParams 同时兼容 JSON 与表单两种回调格式。
// JSON 数字用 json.Number 保留原文，避免验签时重编码导致格式变化。
func parseCallbackParams(r *http.Request) (map[string]any, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	params := map[string]any{}
	if strings.HasPrefix(strings.TrimSpace(string(body)), "{") {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		if err := dec.Decode(&params); err != nil {
			return nil, err
		}
		return params, nil
	}
	values, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, err
	}
	for k, v := range values {
		if len(v) > 0 {
			params[k] = v[0]
		}
	}
	return params, nil
}
