package xgj

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestMarshalBodyNoHTMLEscape(t *testing.T) {
	b, err := MarshalBody(nil)
	if err != nil || string(b) != "{}" {
		t.Fatalf("nil body = %q, err = %v", b, err)
	}
	b, err = MarshalBody(map[string]string{"url": "https://a.com/x?a=1&b=2", "msg": "中文"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "https://a.com/x?a=1&b=2") || !strings.Contains(string(b), "中文") {
		t.Fatalf("unexpected escaping in %s", b)
	}
}

func TestClientRefundDetailAndAgree(t *testing.T) {
	var gotPath, gotQueryAppID, gotQuerySign string
	var gotBody []byte
	var gotAgree AgreeRefundReq

	c := NewClient("https://open.goofish.pro", "app1", "sec1", "")
	c.HTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			gotPath = r.URL.Path
			gotQueryAppID = r.URL.Query().Get("appid")
			gotQuerySign = r.URL.Query().Get("sign")
			ts, _ := strconv.ParseInt(r.URL.Query().Get("timestamp"), 10, 64)
			gotBody, _ = io.ReadAll(r.Body)

			if !VerifySign("app1", "sec1", gotBody, ts, gotQuerySign) {
				return jsonResp(http.StatusUnauthorized, "bad sign"), nil
			}
			switch r.URL.Path {
			case PathRefundDetail:
				return jsonResp(http.StatusOK, `{
					"code":0,"msg":"OK",
					"data":{
						"refund_no":"RF999",
						"order_no":"ORD123",
						"refund_type":1,
						"refund_status":1,
						"apply_amount":1500,
						"refund_reason":"拍错了"
					}
				}`), nil
			case PathRefundAgree:
				_ = json.Unmarshal(gotBody, &gotAgree)
				return jsonResp(http.StatusOK, `{"code":0,"msg":"OK","data":{}}`), nil
			default:
				return jsonResp(http.StatusOK, `{"code":500,"msg":"unknown path"}`), nil
			}
		}),
	}

	rd, err := c.RefundDetail(context.Background(), "ORD123")
	if err != nil {
		t.Fatalf("RefundDetail error: %v", err)
	}
	if gotPath != PathRefundDetail || gotQueryAppID != "app1" {
		t.Fatalf("unexpected path=%s appid=%s", gotPath, gotQueryAppID)
	}
	if rd.RefundNo != "RF999" || rd.RefundType != RefundTypeMoneyOnly || rd.ApplyAmount != 1500 || rd.RefundReason != "拍错了" {
		t.Fatalf("unexpected RefundDetail: %+v", rd)
	}

	if err := c.AgreeRefund(context.Background(), AgreeRefundReq{OrderNo: "ORD123"}); err != nil {
		t.Fatalf("AgreeRefund error: %v", err)
	}
	if gotPath != PathRefundAgree || gotAgree.OrderNo != "ORD123" || !bytes.Contains(gotBody, []byte(`"ORD123"`)) {
		t.Fatalf("unexpected AgreeRefund call path=%s req=%+v", gotPath, gotAgree)
	}
}

func TestClientErrors(t *testing.T) {
	noCred := NewClient("https://open.goofish.pro", "", "", "")
	if _, err := noCred.RefundDetail(context.Background(), "ORD1"); !errors.Is(err, ErrNoCredentials) {
		t.Fatalf("want ErrNoCredentials, got %v", err)
	}

	c := NewClient("https://open.goofish.pro", "app1", "sec1", "")
	c.HTTP = &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return jsonResp(http.StatusOK, `{"code":1001,"msg":"应用不存在或已下线"}`), nil
		}),
	}

	err := c.AgreeRefund(context.Background(), AgreeRefundReq{OrderNo: "ORD1"})
	if err == nil || !strings.Contains(err.Error(), "code=1001") {
		t.Fatalf("expected api error with code=1001, got %v", err)
	}
}
