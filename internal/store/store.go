// Package store 幂等记录与审计日志。起步用 JSON 文件，量大后可换 MySQL（实现同样的方法即可）。
//
// 所有方法都返回 / 保存副本，处理中的 Event 不与 map 共享内存。
package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Event struct {
	Key          string    `json:"key"` // 幂等键（有闲管家凭证时按 refund_no 区分，无凭证时按订单号+状态）
	OrderNo      string    `json:"order_no"`
	RefundNo     string    `json:"refund_no,omitempty"`
	OrderStatus  int       `json:"order_status"`
	RefundStatus int       `json:"refund_status"`
	RefundType   int       `json:"refund_type,omitempty"`
	ApplyAmount  int64     `json:"apply_amount,omitempty"`
	RefundReason string    `json:"refund_reason,omitempty"`
	Action       string    `json:"action"`
	Reason       string    `json:"reason"`
	Result       string    `json:"result"` // processing | done | dry_run | manual | failed | retrying | refused
	Attempts     int       `json:"attempts"`
	CancelSent   bool      `json:"cancel_sent"` // 已向上游发起撤单
	CancelAt     time.Time `json:"cancel_at,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CloseResult 上游撤单回调结果（按闲鱼订单号保存最新一次）。
type CloseResult struct {
	Status       int       `json:"status"` // 1 处理中 / 2 成功 / 3 失败
	HasBackMoney string    `json:"has_back_money,omitempty"`
	Hints        string    `json:"hints,omitempty"`
	At           time.Time `json:"at"`
}

type Store struct {
	mu           sync.Mutex
	path         string
	Events       map[string]*Event       `json:"events"`
	CloseResults map[string]*CloseResult `json:"close_results,omitempty"`
}

func Open(path string) (*Store, error) {
	s := &Store{path: path, Events: map[string]*Event{}, CloseResults: map[string]*CloseResult{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, err
	}
	if s.Events == nil {
		s.Events = map[string]*Event{}
	}
	if s.CloseResults == nil {
		s.CloseResults = map[string]*CloseResult{}
	}
	// 进程重启时中断的处理，改为待重试
	for _, e := range s.Events {
		if e.Result == "processing" {
			e.Result = "retrying"
		}
	}
	return s, nil
}

// Claim 尝试占用幂等键，成功返回事件副本。
// 新事件、或状态为 retrying / failed 的事件可以被占用。
func (s *Store) Claim(key string, init Event) (*Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.Events[key]
	if !ok {
		init.Key = key
		init.Result = "processing"
		init.UpdatedAt = time.Now()
		cp := init
		s.Events[key] = &cp
		return &init, true
	}
	if e.Result == "retrying" || e.Result == "failed" {
		e.Result = "processing"
		cp := *e
		return &cp, true
	}
	cp := *e
	return &cp, false
}

// ResetClosedMockEvents 在无闲管家凭证（无法拿到 refund_no）的本地联调模式下，
// 收到退款关闭或拒绝退款时清除该订单无 refund_no 的历史幂等键，以便模拟同一订单二次申请退款。
func (s *Store) ResetClosedMockEvents(orderNo string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for k, e := range s.Events {
		if e.OrderNo == orderNo && e.RefundNo == "" && e.Result != "processing" {
			delete(s.Events, k)
			changed = true
		}
	}
	if changed {
		_ = s.flushLocked()
	}
}

// Pending 返回某订单所有待重试的事件副本。
func (s *Store) Pending(orderNo string) []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Event
	for _, e := range s.Events {
		if e.OrderNo == orderNo && e.Result == "retrying" {
			out = append(out, *e)
		}
	}
	return out
}

// AllPending 返回所有待重试事件（启动时恢复用）。
func (s *Store) AllPending() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Event
	for _, e := range s.Events {
		if e.Result == "retrying" {
			out = append(out, *e)
		}
	}
	return out
}

// SetCloseResult 记录上游撤单回调结果。
func (s *Store) SetCloseResult(orderNo string, r CloseResult) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.At.IsZero() {
		r.At = time.Now()
	}
	s.CloseResults[orderNo] = &r
	return s.flushLocked()
}

// CloseResult 返回某订单最近一次撤单回调结果。
func (s *Store) CloseResult(orderNo string) (CloseResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.CloseResults[orderNo]
	if !ok {
		return CloseResult{}, false
	}
	return *r, true
}

func (s *Store) Save(e *Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e.UpdatedAt = time.Now()
	cp := *e
	s.Events[e.Key] = &cp
	return s.flushLocked()
}

func (s *Store) flushLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
