// Package notify 企业微信 / 钉钉机器人文本通知。未配置地址时只打日志。
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"
)

type Notifier struct {
	Webhook string
	Kind    string // wecom | dingtalk
	HTTP    *http.Client
}

func New(webhook, kind string) *Notifier {
	return &Notifier{Webhook: webhook, Kind: kind, HTTP: &http.Client{Timeout: 10 * time.Second}}
}

func (n *Notifier) Send(ctx context.Context, text string) {
	log.Printf("[notify] %s", text)
	if n.Webhook == "" {
		return
	}
	// 企业微信与钉钉的文本消息格式相同
	payload := map[string]any{"msgtype": "text", "text": map[string]string{"content": text}}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.Webhook, bytes.NewReader(b))
	if err != nil {
		log.Printf("[notify] build request: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.HTTP.Do(req)
	if err != nil {
		log.Printf("[notify] send: %v", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("[notify] http %d", resp.StatusCode)
	}
}

func (n *Notifier) Sendf(ctx context.Context, format string, a ...any) {
	n.Send(ctx, fmt.Sprintf(format, a...))
}
