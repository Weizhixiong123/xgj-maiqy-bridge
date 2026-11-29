package xgj

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 官方开放平台接口路径。
const (
	PathOrderDetail        = "/api/open/order/detail"
	PathOrderList          = "/api/open/order/list"
	PathOrderKamList       = "/api/open/order/kam/list"
	PathDummySend          = "/api/open/trade/logistics/dummy/send"
	PathRefundList         = "/api/open/trade/refund/list"
	PathRefundDetail       = "/api/open/trade/refund/detail"
	PathRefundAgree        = "/api/open/trade/refund/operate/agree"
	PathRefundRefuse       = "/api/open/trade/refund/operate/refused"
	PathRefundRefuseReason = "/api/open/trade/refund/refused/reason"
)

// ErrNoCredentials 表示未配置 AppKey 或 AppSecret。
var ErrNoCredentials = errors.New("xgj: 未配置 AppKey/AppSecret")

type Client struct {
	BaseURL   string
	AppKey    string
	AppSecret string
	SellerID  string
	HTTP      *http.Client
}

func NewClient(baseURL, appKey, appSecret, sellerID string) *Client {
	return &Client{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		AppKey:    appKey,
		AppSecret: appSecret,
		SellerID:  sellerID,
		HTTP:      &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) HasCredentials() bool {
	return c.AppKey != "" && c.AppSecret != ""
}

// MarshalBody 生成压缩 JSON：不转义 HTML 字符（& < >）、不转义中文和斜杠；nil 返回 {}。
func MarshalBody(req any) ([]byte, error) {
	if req == nil {
		return []byte("{}"), nil
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(req); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Do 调用开放平台接口：POST JSON，签名参数放在 query 上。
func (c *Client) Do(ctx context.Context, path string, req any, out any) error {
	if !c.HasCredentials() {
		return ErrNoCredentials
	}
	body, err := MarshalBody(req)
	if err != nil {
		return err
	}
	ts := time.Now().Unix()
	q := url.Values{}
	q.Set("appid", c.AppKey)
	q.Set("timestamp", strconv.FormatInt(ts, 10))
	if c.SellerID != "" {
		q.Set("seller_id", c.SellerID)
	}
	q.Set("sign", SignWithSeller(c.AppKey, c.AppSecret, c.SellerID, body, ts))

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+path+"?"+q.Encode(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.HTTP.Do(httpReq)
	if err != nil {
		return fmt.Errorf("xgj %s: %w", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("xgj %s: http %d: %s", path, resp.StatusCode, raw)
	}
	var env Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("xgj %s: bad response: %w", path, err)
	}
	if env.Code != 0 {
		return fmt.Errorf("xgj %s: code=%d msg=%s", path, env.Code, env.Msg)
	}
	if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

// OrderDetail 查询订单详情。
func (c *Client) OrderDetail(ctx context.Context, orderNo string) (*Order, error) {
	var o Order
	if err := c.Do(ctx, PathOrderDetail, map[string]any{"order_no": orderNo}, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// RefundDetail 查询售后订单详情。
func (c *Client) RefundDetail(ctx context.Context, orderNo string) (*RefundDetail, error) {
	var rd RefundDetail
	if err := c.Do(ctx, PathRefundDetail, map[string]any{"order_no": orderNo}, &rd); err != nil {
		return nil, err
	}
	return &rd, nil
}

// AgreeRefund 售后订单同意退款。
func (c *Client) AgreeRefund(ctx context.Context, req AgreeRefundReq) error {
	return c.Do(ctx, PathRefundAgree, req, nil)
}

// RefuseRefund 售后订单拒绝退款。
func (c *Client) RefuseRefund(ctx context.Context, req RefuseRefundReq) error {
	return c.Do(ctx, PathRefundRefuse, req, nil)
}

// RefuseReasons 查询售后订单可选拒绝原因列表。
func (c *Client) RefuseReasons(ctx context.Context, orderNo string) ([]string, error) {
	var out struct {
		RefuseReason []string `json:"refuse_reason"`
	}
	if err := c.Do(ctx, PathRefundRefuseReason, map[string]any{"order_no": orderNo}, &out); err != nil {
		return nil, err
	}
	return out.RefuseReason, nil
}

// DummySend 无需物流发货（sendWay: 1 仅更新订单状态；2 发卡密并更新订单状态）。
func (c *Client) DummySend(ctx context.Context, orderNo string, sendWay int) error {
	return c.Do(ctx, PathDummySend, map[string]any{
		"order_no": orderNo,
		"send_way": sendWay,
	}, nil)
}
