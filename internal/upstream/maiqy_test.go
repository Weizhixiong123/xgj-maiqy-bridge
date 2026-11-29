package upstream

import (
	"strconv"
	"testing"
)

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

func TestRefundConfirmed(t *testing.T) {
	cases := []struct {
		status      int
		total, back float64
		want        bool
	}{
		{5, 25.07, 25.07, true},
		{4, 25.07, 25.07, true},
		{5, 25.07, 10, false}, // 部分退款
		{4, 25.07, 0, false},  // 取消但未退款
		{3, 25.07, 25.07, false},
		{2, 1, 0, false},
	}
	for _, c := range cases {
		if got := RefundConfirmed(c.status, c.total, c.back); got != c.want {
			t.Errorf("RefundConfirmed(%d,%v,%v)=%v want %v", c.status, c.total, c.back, got, c.want)
		}
	}
}
