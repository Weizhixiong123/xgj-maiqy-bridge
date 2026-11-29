package upstream

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Maiqy 卡速售 2.0 商户接口适配器（/api/v1）。
type Maiqy struct {
	BaseURL     string // 平台域名，如 https://xxx.com
	AppID       string // Header UserId
	APIKey      string // 签名密钥
	CallbackURL string // 撤单回调地址（可空，空则只能靠轮询）
	HTTP        *http.Client
}

func NewMaiqy(baseURL, appID, apiKey, callbackURL string) *Maiqy {
	return &Maiqy{
		BaseURL:     strings.TrimRight(baseURL, "/"),
		AppID:       appID,
		APIKey:      apiKey,
		CallbackURL: callbackURL,
		HTTP:        &http.Client{Timeout: 15 * time.Second},
	}
}

func (m *Maiqy) Name() string { return "maiqy" }

// ---------- 签名 ----------

// CanonicalJSON 按卡速售规则序列化：map 键按 ASCII 升序（encoding/json 对 map 自动排序）、
// 不转义斜杠与中文、不转义 HTML、无多余空白；空参数为 {}。
func CanonicalJSON(params map[string]any) ([]byte, error) {
	if params == nil {
		params = map[string]any{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(params); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// MaiqySign = sha1(timestamp + body + apikey)
func MaiqySign(timestamp string, body []byte, apiKey string) string {
	h := sha1.Sum([]byte(timestamp + string(body) + apiKey))
	return hex.EncodeToString(h[:])
}

// VerifyCallback 校验回调签名：去掉 sign / card_list / express_list 后排序序列化。
func (m *Maiqy) VerifyCallback(params map[string]any) bool {
	sign, _ := params["sign"].(string)
	ts := fmt.Sprint(params["time"])
	if sign == "" || ts == "" {
		return false
	}
	cp := make(map[string]any, len(params))
	for k, v := range params {
		switch k {
		case "sign", "card_list", "express_list":
			continue
		}
		cp[k] = v
	}
	body, err := CanonicalJSON(cp)
	if err != nil {
		return false
	}
	want := MaiqySign(ts, body, m.APIKey)
	return subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(sign))) == 1
}

// ---------- 请求 ----------

type maiqyResp struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// APIError 业务错误（code != 200），只能靠 Msg 区分原因。
type APIError struct {
	Path string
	Code int
	Msg  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("maiqy %s: code=%d msg=%s", e.Path, e.Code, e.Msg)
}

func (m *Maiqy) do(ctx context.Context, path string, params map[string]any, out any) error {
	body, err := CanonicalJSON(params)
	if err != nil {
		return err
	}
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Sign", MaiqySign(ts, body, m.APIKey))
	req.Header.Set("Timestamp", ts)
	req.Header.Set("UserId", m.AppID)

	resp, err := m.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("maiqy %s: %w", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	var r maiqyResp
	if err := json.Unmarshal(raw, &r); err != nil {
		return fmt.Errorf("maiqy %s: http %d bad response: %.200s", path, resp.StatusCode, raw)
	}
	if r.Code != 200 {
		return &APIError{Path: path, Code: r.Code, Msg: r.Msg}
	}
	if out != nil && len(r.Data) > 0 && string(r.Data) != "null" {
		return json.Unmarshal(r.Data, out)
	}
	return nil
}

// flexStr 兼容文档里“声明 string、实际返回数字”的字段。
type flexStr string

func (f *flexStr) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexStr(s)
		return nil
	}
	*f = flexStr(b)
	return nil
}

func (f flexStr) float() float64 {
	v, _ := strconv.ParseFloat(strings.TrimSpace(string(f)), 64)
	return v
}

func (f flexStr) int() (int, error) { return strconv.Atoi(strings.TrimSpace(string(f))) }

type maiqyOrder struct {
	OrderSN         string  `json:"ordersn"`
	ExternalOrderNo string  `json:"external_orderno"`
	Status          flexStr `json:"status"`
	TotalPrice      flexStr `json:"total_price"`
	HasBackMoney    flexStr `json:"has_back_money"`
	RechargeHints   string  `json:"recharge_hints"`
}

// MapState 卡速售订单状态 → 桥接状态。
//
//	-1 未支付 / 1 等待处理 / 2 正在处理 → 处理中（保守：需撤单）
//	3 交易成功（有退款金额则为部分退款）
//	4 取消交易（未出货）
//	5 已退款（退款金额小于订单金额则为部分退款）
func MapState(status int, total, back float64) State {
	switch status {
	case -1, 1, 2:
		return StateProcessing
	case 3:
		if back > 0 {
			return StatePartial
		}
		return StateSuccess
	case 4:
		return StateCancelled
	case 5:
		if back > 0 && total > 0 && back < total {
			return StatePartial
		}
		return StateCancelled
	default:
		return StateUnknown
	}
}

// RefundConfirmed 上游订单已取消/已退款，且退款金额覆盖订单金额（钱已全额回到卡速售余额）。
func RefundConfirmed(status int, total, back float64) bool {
	if status != 4 && status != 5 {
		return false
	}
	return back > 0 && back+0.0001 >= total
}

// Query 用闲鱼订单号（external_orderno）查询上游订单。
// 要求：所有上游订单都由桥接下单，且 external_orderno = 闲鱼订单号。
func (m *Maiqy) Query(ctx context.Context, orderNo string) (*Order, error) {
	if orderNo == "" || strings.Contains(orderNo, ",") {
		return nil, errors.New("maiqy: 非法订单号")
	}
	var list []maiqyOrder
	if err := m.do(ctx, "/api/v1/order/info", map[string]any{"external_orderno": orderNo, "day": "0"}, &list); err != nil {
		return nil, err
	}
	var matched []maiqyOrder
	for _, o := range list {
		if o.ExternalOrderNo == orderNo {
			matched = append(matched, o)
		}
	}
	switch len(matched) {
	case 0:
		return &Order{OrderNo: orderNo, State: StateNotSubmitted}, nil
	case 1:
	default:
		// 一个闲鱼订单对应多笔上游订单，无法自动判断
		return nil, fmt.Errorf("maiqy: 订单 %s 匹配到 %d 笔上游订单", orderNo, len(matched))
	}
	o := matched[0]
	st, err := o.Status.int()
	if err != nil {
		return nil, fmt.Errorf("maiqy: 无法解析状态 %q", o.Status)
	}
	total, back := o.TotalPrice.float(), o.HasBackMoney.float()
	return &Order{
		OrderNo:    orderNo,
		UpstreamID: o.OrderSN,
		State:      MapState(st, total, back),
		// 卡速售没有任何接口能查询卡密是否已使用
		CardRedeemed:    nil,
		RefundConfirmed: RefundConfirmed(st, total, back),
	}, nil
}

// Cancel 发起撤单。返回 Accepted 仅代表受理，最终结果需等撤单回调或再次 Query。
func (m *Maiqy) Cancel(ctx context.Context, orderNo string) (*CancelResult, error) {
	o, err := m.Query(ctx, orderNo)
	if err != nil {
		return nil, err
	}
	switch o.State {
	case StateNotSubmitted:
		return nil, errors.New("maiqy: 上游无此订单，无需撤单")
	case StateCancelled:
		if o.RefundConfirmed {
			return &CancelResult{Confirmed: true, Message: "上游已取消且已退回余额"}, nil
		}
		// 已取消但退款金额未到账：视为已受理，继续等待
		return &CancelResult{Accepted: true, Message: "上游已取消，等待退款到账"}, nil
	}
	params := map[string]any{"ordersn": o.UpstreamID}
	if m.CallbackURL != "" {
		params["callbackUrl"] = m.CallbackURL
	}
	if err := m.do(ctx, "/api/v1/order/close", params, nil); err != nil {
		return nil, err
	}
	return &CancelResult{Accepted: true, Message: "撤单已受理，等待结果"}, nil
}
