package upstream

import (
	"context"
	"sync"
)

// Mock 用于本地联调：默认所有订单都是“未提交”；撤单立即确认成功。
type Mock struct {
	mu     sync.Mutex
	Orders map[string]*Order
}

func NewMock() *Mock { return &Mock{Orders: map[string]*Order{}} }

func (m *Mock) Name() string { return "mock" }

func (m *Mock) Set(o *Order) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Orders[o.OrderNo] = o
}

func (m *Mock) Query(_ context.Context, orderNo string) (*Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.Orders[orderNo]; ok {
		cp := *o
		return &cp, nil
	}
	return &Order{OrderNo: orderNo, State: StateNotSubmitted}, nil
}

func (m *Mock) Cancel(_ context.Context, orderNo string) (*CancelResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.Orders[orderNo]
	if !ok {
		o = &Order{OrderNo: orderNo}
		m.Orders[orderNo] = o
	}
	o.State = StateCancelled
	o.RefundConfirmed = true
	return &CancelResult{Confirmed: true, Message: "mock cancelled"}, nil
}
