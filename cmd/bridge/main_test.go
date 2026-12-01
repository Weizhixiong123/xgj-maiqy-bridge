package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"xgj-maiqy-bridge/internal/config"
	"xgj-maiqy-bridge/internal/notify"
	"xgj-maiqy-bridge/internal/service"
	"xgj-maiqy-bridge/internal/store"
	"xgj-maiqy-bridge/internal/upstream"
	"xgj-maiqy-bridge/internal/xgj"
)

func TestHealthcheckURL(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{":8080", "http://127.0.0.1:8080/healthz"},
		{"0.0.0.0:9090", "http://127.0.0.1:9090/healthz"},
		{"127.0.0.1:18080", "http://127.0.0.1:18080/healthz"},
		{"[::]:8080", "http://127.0.0.1:8080/healthz"},
		{"invalid", "http://127.0.0.1:8080/healthz"},
	}
	for _, c := range cases {
		if got := healthcheckURL(c.in); got != c.want {
			t.Fatalf("healthcheckURL(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestXgjPushHandlerVerifyAndResp(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		XgjAppKey:     "app1",
		XgjAppSecret:  "sec1",
		XgjVerifyPush: true,
	}
	svc := &service.RefundService{
		Xgj:           xgj.NewClient("https://open.goofish.pro", "", "", ""),
		Upstream:      upstream.NewMock(),
		Store:         st,
		Notifier:      notify.New("", "wecom"),
		RetryMax:      1,
		RetryInterval: time.Minute,
	}

	var bgWG sync.WaitGroup
	h := xgjPushHandler(cfg, svc, &bgWG)

	body := []byte(`{"order_no":"ORD_HTTP_1","order_status":12,"refund_status":1}`)
	ts := time.Now().Unix()
	sign := xgj.Sign("app1", "sec1", body, ts)

	// 1. 合法签名
	req := httptest.NewRequest(http.MethodPost, "/webhook/xgj/order?appid=app1&timestamp="+strconv.FormatInt(ts, 10)+"&sign="+sign, strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	bgWG.Wait()

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp xgj.PushResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Result != "success" || resp.Msg == "" {
		t.Fatalf("unexpected push resp: %+v", resp)
	}

	// 2. 错误签名
	badReq := httptest.NewRequest(http.MethodPost, "/webhook/xgj/order?appid=app1&timestamp="+strconv.FormatInt(ts, 10)+"&sign=bad", strings.NewReader(string(body)))
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", badRec.Code)
	}
	var failResp xgj.PushResp
	if err := json.Unmarshal(badRec.Body.Bytes(), &failResp); err != nil || failResp.Result != "fail" {
		t.Fatalf("unexpected fail resp: %s", badRec.Body.String())
	}
}
