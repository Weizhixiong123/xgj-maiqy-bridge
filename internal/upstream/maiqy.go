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

func (e *APIError) Error() string { return fmt.Sprintf("maiqy %s: code=%d msg=%s", e.Path, e.Code, e.Msg) }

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

// BaseOrderNo 去掉闲管家虚拟货源子单后缀（例如 "5117548213586022444-00" -> "5117548213586022444"）。
func BaseOrderNo(extNo string) string {
	idx := strings.LastIndexByte(extNo, '-')
	if idx <= 0 || idx == len(extNo)-1 {
		return extNo
	}
	suffix := extNo[idx+1:]
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return extNo
		}
	}
	return extNo[:idx]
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

func (m *Maiqy) querySubOrders(ctx context.Context, orderNo string) ([]maiqyOrder, error) {
	if orderNo == "" || strings.Contains(orderNo, ",") {
		return nil, errors.New("maiqy: 非法订单号")
	}

	var matched []maiqyOrder
	seen := map[string]bool{}
	add := func(o maiqyOrder) {
		if o.OrderSN != "" && seen[o.OrderSN] {
			return
		}
		if o.OrderSN != "" {
			seen[o.OrderSN] = true
		}
		matched = append(matched, o)
	}

	// 1. 先按主订单号查询（兼容直接传闲鱼单号，以及接口前缀/模糊匹配返回子单）
	var list []maiqyOrder
	if err := m.do(ctx, "/api/v1/order/info", map[string]any{"external_orderno": orderNo, "day": "0"}, &list); err != nil {
		return nil, err
	}
	for _, o := range list {
		if o.ExternalOrderNo == orderNo || BaseOrderNo(o.ExternalOrderNo) == orderNo {
			add(o)
		}
	}
	if len(matched) > 0 {
		return matched, nil
	}

	// 2. 若精确查无结果，尝试闲管家虚拟货源子单格式（-00, -01, ...）
	for i := 0; i < 20; i++ {
		subNo := fmt.Sprintf("%s-%02d", orderNo, i)
		var subList []maiqyOrder
		if err := m.do(ctx, "/api/v1/order/info", map[string]any{"external_orderno": subNo, "day": "0"}, &subList); err != nil {
			return nil, err
		}
		found := false
		for _, o := range subList {
			if o.ExternalOrderNo == subNo {
				add(o)
				found = true
			}
		}
		if !found {
			break
		}
	}
	return matched, nil
}

// AggregateOrders 聚合同一闲鱼订单关联的一笔或多笔上游子单状态。
func AggregateOrders(orderNo string, matched []maiqyOrder) (*Order, error) {
	if len(matched) == 0 {
		return &Order{OrderNo: orderNo, State: StateNotSubmitted}, nil
	}

	var ids []string
	allCancelled := true
	allSuccess := true
	hasProcessing := false
	hasPartial := false
	hasCancelled := false
	hasUnknown := false

	for _, o := range matched {
		st, err := o.Status.int()
		if err != nil {
			return nil, fmt.Errorf("maiqy: 无法解析状态 %q", o.Status)
		}
		s := MapState(st, o.TotalPrice.float(), o.HasBackMoney.float())
		if o.OrderSN != "" {
			ids = append(ids, o.OrderSN)
		}
		if s != StateCancelled {
			allCancelled = false
		}
		if s != StateSuccess {
			allSuccess = false
		}
		switch s {
		case StateProcessing:
			hasProcessing = true
		case StatePartial:
			hasPartial = true
		case StateCancelled:
			hasCancelled = true
		case StateUnknown:
			hasUnknown = true
		}
	}

	var agg State
	switch {
	case hasUnknown:
		agg = StateUnknown
	case allCancelled:
		agg = StateCancelled
	case hasProcessing:
		agg = StateProcessing
	case hasPartial || (hasCancelled && !allCancelled):
		agg = StatePartial
	case allSuccess:
		agg = StateSuccess
	default:
		agg = StateUnknown
	}

	return &Order{
		OrderNo:      orderNo,
		UpstreamID:   strings.Join(ids, ","),
		State:        agg,
		CardRedeemed: nil, // 卡速售没有任何接口能查询卡密是否已使用
	}, nil
}

// Query 用闲鱼订单号（external_orderno）查询上游订单，自动兼容 -00 子单格式。
func (m *Maiqy) Query(ctx context.Context, orderNo string) (*Order, error) {
	matched, err := m.querySubOrders(ctx, orderNo)
	if err != nil {
		return nil, err
	}
	return AggregateOrders(orderNo, matched)
}

// Cancel 发起撤单。
// 遇到业务拒绝（code=400）返回 Rejected=true，网络/500 返回 error；Accepted 需等待回调或轮询。
func (m *Maiqy) Cancel(ctx context.Context, orderNo string) (*CancelResult, error) {
	matched, err := m.querySubOrders(ctx, orderNo)
	if err != nil {
		return nil, err
	}
	if len(matched) == 0 {
		return &CancelResult{Rejected: true, Message: "上游无此订单"}, nil
	}

	var toClose []maiqyOrder
	for _, o := range matched {
		st, err := o.Status.int()
		if err != nil {
			return nil, fmt.Errorf("maiqy: 无法解析状态 %q", o.Status)
		}
		s := MapState(st, o.TotalPrice.float(), o.HasBackMoney.float())
		switch s {
		case StateCancelled:
			// 已取消/全额退款，无需再撤
		case StatePartial:
			return &CancelResult{Rejected: true, Message: "上游订单已部分退款，需人工核实"}, nil
		default:
			toClose = append(toClose, o)
		}
	}

	if len(toClose) == 0 {
		return &CancelResult{Confirmed: true, Message: "上游已取消/已退款"}, nil
	}

	for _, o := range toClose {
		params := map[string]any{"ordersn": o.OrderSN}
		if m.CallbackURL != "" {
			params["callbackUrl"] = m.CallbackURL
		}
		if err := m.do(ctx, "/api/v1/order/close", params, nil); err != nil {
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Code == 400 {
				return &CancelResult{Rejected: true, Message: apiErr.Msg}, nil
			}
			return nil, err
		}
	}
	return &CancelResult{Accepted: true, Message: "撤单已受理，等待结果"}, nil
}
