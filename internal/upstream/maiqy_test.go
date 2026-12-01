package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func maiqyHTTPResp(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestCanonicalJSONAndSignDocExample(t *testing.T) {
	// 文档 1.3 签名示例
	body, err := CanonicalJSON(map[string]any{
		"ordersn":          "D100759082558859640832",
		"day":              10,
		"external_orderno": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantBody := `{"day":10,"external_orderno":"","ordersn":"D100759082558859640832"}`
	if string(body) != wantBody {
		t.Fatalf("body = %s, want %s", body, wantBody)
	}
	got := MaiqySign("1696645385740", body, "H0YnuPpcVtx7rQdMTbjN6932s5oDOqFa")
	if got != "15b8f541eb10e3fbb33efd92c8d52d50ddca0784" {
		t.Fatalf("sign = %s", got)
	}
}

func TestCanonicalJSONNoEscape(t *testing.T) {
	body, _ := CanonicalJSON(map[string]any{"url": "http://a.com/x?a=1&b=2", "name": "中文"})
	want := `{"name":"中文","url":"http://a.com/x?a=1&b=2"}`
	if string(body) != want {
		t.Fatalf("got %s", body)
	}
	empty, _ := CanonicalJSON(nil)
	if string(empty) != "{}" {
		t.Fatalf("empty = %s", empty)
	}
}

func TestVerifyCallback(t *testing.T) {
	m := NewMaiqy("http://x", "id", "key", "")
	params := map[string]any{
		"external_orderno": "X1",
		"ordersn":          "D1",
		"close_status":     "2",
		"has_back_money":   "1.00",
		"time":             "1696645385740",
		"card_list":        "ignored",
	}
	cp := map[string]any{}
	for k, v := range params {
		if k != "card_list" {
			cp[k] = v
		}
	}
	body, _ := CanonicalJSON(cp)
	params["sign"] = MaiqySign("1696645385740", body, "key")
	if !m.VerifyCallback(params) {
		t.Fatal("should verify")
	}
	params["has_back_money"] = "9.99"
	if m.VerifyCallback(params) {
		t.Fatal("tampered should fail")
	}
}

func TestMapState(t *testing.T) {
	cases := []struct {
		status      int
		total, back float64
		want        State
	}{
		{-1, 1, 0, StateProcessing},
		{1, 1, 0, StateProcessing},
		{2, 1, 0, StateProcessing},
		{3, 1, 0, StateSuccess},
		{3, 1, 0.5, StatePartial},
		{4, 1, 0, StateCancelled},
		{5, 1, 1, StateCancelled},
		{5, 1, 0.3, StatePartial},
		{9, 1, 0, StateUnknown},
	}
	for _, c := range cases {
		t.Run(strconv.Itoa(c.status), func(t *testing.T) {
			if got := MapState(c.status, c.total, c.back); got != c.want {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

func TestBaseOrderNo(t *testing.T) {
	cases := []struct{ in, want string }{
		{"5117548213586022444-00", "5117548213586022444"},
		{"5117548213586022444-12", "5117548213586022444"},
		{"5117548213586022444", "5117548213586022444"},
		{"ORD-ABC", "ORD-ABC"},
		{"-00", "-00"},
	}
	for _, c := range cases {
		if got := BaseOrderNo(c.in); got != c.want {
			t.Fatalf("BaseOrderNo(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestQueryAndCancelWithSubOrders(t *testing.T) {
	var closed []string
	rejectClose := false

	m := NewMaiqy("https://kss.local", "app1", "key1", "https://cb.local/close")
	m.HTTP = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			var req map[string]any
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &req)

			switch r.URL.Path {
			case "/api/v1/order/info":
				ext, _ := req["external_orderno"].(string)
				switch ext {
				case "5117548213586022444":
					return maiqyHTTPResp(`{"code":200,"msg":"ok","data":[]}`), nil
				case "5117548213586022444-00":
					return maiqyHTTPResp(`{"code":200,"msg":"ok","data":[{"ordersn":"SN0","external_orderno":"5117548213586022444-00","status":3,"total_price":"15.00","has_back_money":"0.00"}]}`), nil
				case "5117548213586022444-01":
					return maiqyHTTPResp(`{"code":200,"msg":"ok","data":[{"ordersn":"SN1","external_orderno":"5117548213586022444-01","status":5,"total_price":"15.00","has_back_money":"15.00"}]}`), nil
				default:
					return maiqyHTTPResp(`{"code":200,"msg":"ok","data":[]}`), nil
				}
			case "/api/v1/order/close":
				if rejectClose {
					return maiqyHTTPResp(`{"code":400,"msg":"买家已点餐出餐，不支持撤单"}`), nil
				}
				sn, _ := req["ordersn"].(string)
				closed = append(closed, sn)
				return maiqyHTTPResp(`{"code":200,"msg":"撤单成功"}`), nil
			}
			return maiqyHTTPResp(`{"code":500,"msg":"unexpected"}`), nil
		}),
	}

	// SN0 成功 + SN1 已取消 -> 聚合为部分退款
	o, err := m.Query(context.Background(), "5117548213586022444")
	if err != nil {
		t.Fatal(err)
	}
	if o.State != StatePartial || o.UpstreamID != "SN0,SN1" {
		t.Fatalf("unexpected order: %+v", o)
	}

	// 发起撤单时只对未取消的 SN0 调用 /close
	res, err := m.Cancel(context.Background(), "5117548213586022444")
	if err != nil || !res.Accepted {
		t.Fatalf("want Accepted, got res=%+v err=%v", res, err)
	}
	if len(closed) != 1 || closed[0] != "SN0" {
		t.Fatalf("want only SN0 closed, got %v", closed)
	}

	// 上游业务拒绝（code=400）应返回 Rejected=true 而不是 error
	rejectClose = true
	res, err = m.Cancel(context.Background(), "5117548213586022444")
	if err != nil || !res.Rejected {
		t.Fatalf("want Rejected=true without err, got res=%+v err=%v", res, err)
	}
}
