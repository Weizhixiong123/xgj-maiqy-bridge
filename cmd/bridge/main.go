package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"xgj-maiqy-bridge/internal/config"
	"xgj-maiqy-bridge/internal/notify"
	"xgj-maiqy-bridge/internal/service"
	"xgj-maiqy-bridge/internal/store"
	"xgj-maiqy-bridge/internal/upstream"
	"xgj-maiqy-bridge/internal/xgj"
)

func main() {
	cfg := config.Load()

	st, err := store.Open(cfg.DataFile)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}

	client := xgj.NewClient(cfg.XgjBaseURL, cfg.XgjAppKey, cfg.XgjAppSecret, cfg.XgjSellerID)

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
		Xgj:           client,
		Upstream:      up,
		Store:         st,
		Notifier:      notify.New(cfg.NotifyWebhook, cfg.NotifyKind),
		AutoRefund:    cfg.AutoRefundEnabled,
		AutoRefuse:    cfg.AutoRefuseEnabled,
		RefuseReason:  cfg.XgjRefuseReason,
		RefuseExplain: cfg.XgjRefuseExplain,
		RetryMax:      cfg.RetryMax,
		RetryInterval: cfg.RetryInterval,
	}
	svc.ResumePending(context.Background())

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("POST /webhook/xgj/order", xgjPushHandler(cfg, svc))
	if maiqy != nil {
		// 订单异步回调 与 撤单回调 处理方式相同：验签后触发重新判断
		mux.HandleFunc("POST /webhook/maiqy/order", maiqyCallbackHandler(maiqy, svc, st))
		mux.HandleFunc("POST /webhook/maiqy/close", maiqyCallbackHandler(maiqy, svc, st))
	}

	srv := &http.Server{Addr: cfg.ListenAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Printf("listening on %s (upstream=%s, auto_refund=%v, verify_push=%v)",
			cfg.ListenAddr, up.Name(), cfg.AutoRefundEnabled, cfg.XgjVerifyPush)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
}

func writeXgjResp(w http.ResponseWriter, status int, result, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(xgj.PushResp{Result: result, Msg: msg})
}

// xgjPushHandler 接收闲管家订单推送：验签 → 解析 → 立即应答 → 后台处理。
func xgjPushHandler(cfg *config.Config, svc *service.RefundService) http.HandlerFunc {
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

		go svc.HandlePush(context.Background(), p)

		writeXgjResp(w, http.StatusOK, "success", "接收成功")
	}
}

// maiqyCallbackHandler 接收卡速售回调：验签 → 返回 "ok" → 重新判断该订单。
func maiqyCallbackHandler(m *upstream.Maiqy, svc *service.RefundService, st *store.Store) http.HandlerFunc {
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
			// 撤单回调：记录 close_status，撤单失败（3）时不会退款
			if cs, ok := params["close_status"]; ok {
				if n, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(cs))); err == nil {
					if err := st.SetCloseResult(orderNo, store.CloseResult{
						Status:       n,
						HasBackMoney: fmt.Sprint(params["has_back_money"]),
						Hints:        fmt.Sprint(params["recharge_hints"]),
					}); err != nil {
						log.Printf("[maiqy cb] save close result %s: %v", orderNo, err)
					}
				}
			}
			go svc.Recheck(context.Background(), orderNo)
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
