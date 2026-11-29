package service

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"xgj-maiqy-bridge/internal/notify"
	"xgj-maiqy-bridge/internal/store"
	"xgj-maiqy-bridge/internal/upstream"
	"xgj-maiqy-bridge/internal/xgj"
)

type fakeXgj struct {
	mu          sync.Mutex
	hasCreds    bool
	refunds     map[string]*xgj.RefundDetail
	agreedCalls []string
	refusedReqs []xgj.RefuseRefundReq
	reasons     []string
}

func (f *fakeXgj) RefuseRefund(_ context.Context, req xgj.RefuseRefundReq) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusedReqs = append(f.refusedReqs, req)
	return nil
}

func (f *fakeXgj) RefuseReasons(_ context.Context, _ string) ([]string, error) {
	return f.reasons, nil
}

func (f *fakeXgj) refusedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.refusedReqs)
}

func (f *fakeXgj) HasCredentials() bool { return f.hasCreds }

func (f *fakeXgj) RefundDetail(_ context.Context, orderNo string) (*xgj.RefundDetail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rd, ok := f.refunds[orderNo]; ok {
		cp := *rd
		return &cp, nil
	}
	return nil, xgj.ErrNoCredentials
}

func (f *fakeXgj) AgreeRefund(_ context.Context, req xgj.AgreeRefundReq) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agreedCalls = append(f.agreedCalls, req.OrderNo)
	return nil
}

func (f *fakeXgj) agreedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.agreedCalls)
}

type fakeUpstream struct {
	mu     sync.Mutex
	orders map[string]*upstream.Order
	cancel map[string]*upstream.CancelResult
}

func (u *fakeUpstream) Name() string { return "fake" }

func (u *fakeUpstream) Query(_ context.Context, orderNo string) (*upstream.Order, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if o, ok := u.orders[orderNo]; ok {
		cp := *o
		return &cp, nil
	}
	return &upstream.Order{OrderNo: orderNo, State: upstream.StateNotSubmitted}, nil
}

func (u *fakeUpstream) Cancel(_ context.Context, orderNo string) (*upstream.CancelResult, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if r, ok := u.cancel[orderNo]; ok {
		return r, nil
	}
	return &upstream.CancelResult{Accepted: true, Message: "accepted"}, nil
}

func newTestSvc(t *testing.T, auto bool) (*RefundService, *fakeXgj, *fakeUpstream, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	fx := &fakeXgj{hasCreds: true, refunds: map[string]*xgj.RefundDetail{}}
	fu := &fakeUpstream{orders: map[string]*upstream.Order{}, cancel: map[string]*upstream.CancelResult{}}
	svc := &RefundService{
		Xgj:           fx,
		Upstream:      fu,
		Store:         st,
		Notifier:      notify.New("", "wecom"),
		AutoRefund:    auto,
		RetryMax:      3,
		RetryInterval: time.Hour,
	}
	return svc, fx, fu, st
}

func TestHandlePushWaitShipAutoAgree(t *testing.T) {
	svc, fx, fu, _ := newTestSvc(t, true)
	fx.refunds["ORD1"] = &xgj.RefundDetail{
		RefundNo: "RF1", OrderNo: "ORD1", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied, ApplyAmount: 1000,
	}
	fu.orders["ORD1"] = &upstream.Order{OrderNo: "ORD1", State: upstream.StateNotSubmitted}

	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD1", OrderStatus: xgj.OrderWaitShip, RefundStatus: xgj.RefundApplied})
	if fx.agreedCount() != 1 {
		t.Fatalf("want 1 agree call, got %d", fx.agreedCount())
	}
}

func TestHandlePushCancelUpstreamThenRecheck(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	fx.refunds["ORD2"] = &xgj.RefundDetail{
		RefundNo: "RF2", OrderNo: "ORD2", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied,
	}
	fu.orders["ORD2"] = &upstream.Order{OrderNo: "ORD2", State: upstream.StateProcessing}

	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD2", OrderStatus: xgj.OrderWaitShip, RefundStatus: xgj.RefundApplied})
	if fx.agreedCount() != 0 {
		t.Fatalf("should not agree before upstream cancelled")
	}
	if len(st.Pending("ORD2")) != 1 {
		t.Fatalf("want 1 pending event, got %d", len(st.Pending("ORD2")))
	}

	// 上游撤单完成回调触发 Recheck
	fu.orders["ORD2"].State = upstream.StateCancelled
	svc.Recheck(context.Background(), "ORD2")
	if fx.agreedCount() != 1 {
		t.Fatalf("want 1 agree call after recheck, got %d", fx.agreedCount())
	}
}

func TestHandlePushShippedAndReturnGoodsNeverAutoRefund(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)

	// 已发货 + 上游成功 -> 先撤单，撤单结果出来之前不退款
	fx.refunds["ORD3"] = &xgj.RefundDetail{
		RefundNo: "RF3", OrderNo: "ORD3", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied,
	}
	fu.orders["ORD3"] = &upstream.Order{OrderNo: "ORD3", State: upstream.StateSuccess}
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD3", OrderStatus: xgj.OrderShipped, RefundStatus: xgj.RefundApplied})

	// 退货退款 -> 人工审核
	fx.refunds["ORD4"] = &xgj.RefundDetail{
		RefundNo: "RF4", OrderNo: "ORD4", RefundType: xgj.RefundTypeReturnGoods, RefundStatus: xgj.RefundApplied,
	}
	fu.orders["ORD4"] = &upstream.Order{OrderNo: "ORD4", State: upstream.StateNotSubmitted}
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD4", OrderStatus: xgj.OrderWaitShip, RefundStatus: xgj.RefundApplied})

	if fx.agreedCount() != 0 {
		t.Fatalf("must not auto agree shipped or return-goods, got %d", fx.agreedCount())
	}
	if e := st.Events["ORD3:rf:RF3:1"]; e.Result != "retrying" || !e.CancelSent {
		t.Fatalf("shipped order should wait for upstream cancel: %+v", e)
	}
	if st.Events["ORD4:rf:RF4:1"].Result != "manual" {
		t.Fatalf("unexpected store states: %+v", st.Events)
	}
}

func TestHandlePushReappliedRefundGetsNewRefundNo(t *testing.T) {
	svc, fx, fu, _ := newTestSvc(t, true)
	fu.orders["ORD5"] = &upstream.Order{OrderNo: "ORD5", State: upstream.StateNotSubmitted}

	// 第一次退款（RF5_1）
	fx.refunds["ORD5"] = &xgj.RefundDetail{
		RefundNo: "RF5_1", OrderNo: "ORD5", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied,
	}
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD5", OrderStatus: xgj.OrderWaitShip, RefundStatus: xgj.RefundApplied})
	// 同一退款单重复推送，幂等跳过
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD5", OrderStatus: xgj.OrderWaitShip, RefundStatus: xgj.RefundApplied})

	// 买家取消后二次发起退款（RF5_2）
	fx.refunds["ORD5"] = &xgj.RefundDetail{
		RefundNo: "RF5_2", OrderNo: "ORD5", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied,
	}
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD5", OrderStatus: xgj.OrderWaitShip, RefundStatus: xgj.RefundApplied})

	if fx.agreedCount() != 2 {
		t.Fatalf("want 2 agree calls (once per refund_no), got %d", fx.agreedCount())
	}
}

func TestHandlePushDryRun(t *testing.T) {
	svc, fx, _, st := newTestSvc(t, false)
	fx.hasCreds = false
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "ORD6", OrderStatus: xgj.OrderWaitShip, RefundStatus: xgj.RefundApplied})

	if fx.agreedCount() != 0 {
		t.Fatalf("dry-run must not call AgreeRefund")
	}
	if st.Events["ORD6:12:1"].Result != "dry_run" {
		t.Fatalf("want dry_run, got %+v", st.Events["ORD6:12:1"])
	}
}

func shippedRefund(fx *fakeXgj, fu *fakeUpstream, orderNo string) {
	fx.refunds[orderNo] = &xgj.RefundDetail{
		RefundNo: "RF_" + orderNo, OrderNo: orderNo, RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied,
	}
	fu.orders[orderNo] = &upstream.Order{OrderNo: orderNo, State: upstream.StateSuccess}
}

func pushShipped(svc *RefundService, orderNo string) {
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: orderNo, OrderStatus: xgj.OrderShipped, RefundStatus: xgj.RefundApplied})
}

// 已发货 → 撤单 → 买家未点餐，卡速售撤单成功且钱退回余额 → 自动同意退款
func TestShippedCancelSuccessAgrees(t *testing.T) {
	svc, fx, fu, _ := newTestSvc(t, true)
	shippedRefund(fx, fu, "S1")
	pushShipped(svc, "S1")
	if fx.agreedCount() != 0 {
		t.Fatal("must not agree before cancel result")
	}

	// 只是「已取消」但退款金额未确认 → 仍不退款
	fu.orders["S1"].State = upstream.StateCancelled
	svc.Recheck(context.Background(), "S1")
	if fx.agreedCount() != 0 {
		t.Fatal("must not agree before refund to balance is confirmed")
	}

	fu.orders["S1"].RefundConfirmed = true
	svc.Recheck(context.Background(), "S1")
	if fx.agreedCount() != 1 {
		t.Fatalf("want 1 agree, got %d", fx.agreedCount())
	}
}

// 已发货 → 撤单 → 买家已点餐，卡速售回调撤单失败 → 不退款，只通知
func TestShippedCancelFailedNeverRefunds(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	shippedRefund(fx, fu, "S2")
	pushShipped(svc, "S2")

	st.SetCloseResult("S2", store.CloseResult{Status: upstream.CloseFailed, Hints: "订单已使用"})
	svc.Recheck(context.Background(), "S2")

	if fx.agreedCount() != 0 || fx.refusedCount() != 0 {
		t.Fatalf("agree=%d refuse=%d, want 0/0", fx.agreedCount(), fx.refusedCount())
	}
	if e := st.Events["S2:rf:RF_S2:1"]; e.Result != "manual" {
		t.Fatalf("want manual, got %+v", e)
	}
}

// 撤单失败 + 开启自动拒绝 → 复核后调用拒绝退款
func TestShippedCancelFailedAutoRefuse(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	svc.AutoRefuse, svc.RefuseReason, svc.RefuseExplain = true, "买家已使用", "已点餐出餐"
	fx.reasons = []string{"未沟通协商一致", "买家已使用"}
	shippedRefund(fx, fu, "S3")
	pushShipped(svc, "S3")

	st.SetCloseResult("S3", store.CloseResult{Status: upstream.CloseFailed})
	svc.Recheck(context.Background(), "S3")

	if fx.agreedCount() != 0 || fx.refusedCount() != 1 {
		t.Fatalf("agree=%d refuse=%d, want 0/1", fx.agreedCount(), fx.refusedCount())
	}
	if r := fx.refusedReqs[0]; r.OrderNo != "S3" || r.RefuseReason != "买家已使用" {
		t.Fatalf("bad refuse req %+v", r)
	}
	if e := st.Events["S3:rf:RF_S3:1"]; e.Result != "refused" {
		t.Fatalf("want refused, got %+v", e)
	}
}

// 拒绝原因不在闲管家可选列表 → 不拒绝，转人工
func TestShippedAutoRefuseReasonNotAllowed(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	svc.AutoRefuse, svc.RefuseReason = true, "不存在的原因"
	fx.reasons = []string{"未沟通协商一致"}
	shippedRefund(fx, fu, "S4")
	pushShipped(svc, "S4")

	st.SetCloseResult("S4", store.CloseResult{Status: upstream.CloseFailed})
	svc.Recheck(context.Background(), "S4")

	if fx.agreedCount() != 0 || fx.refusedCount() != 0 {
		t.Fatalf("agree=%d refuse=%d, want 0/0", fx.agreedCount(), fx.refusedCount())
	}
	if e := st.Events["S4:rf:RF_S4:1"]; e.Result != "manual" {
		t.Fatalf("want manual, got %+v", e)
	}
}

// 旧的撤单失败结果（早于本次撤单）不能影响新的售后单
func TestStaleCloseResultIgnored(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	st.SetCloseResult("S5", store.CloseResult{Status: upstream.CloseFailed, At: time.Now().Add(-time.Hour)})
	shippedRefund(fx, fu, "S5")
	pushShipped(svc, "S5")

	fu.orders["S5"].State = upstream.StateCancelled
	fu.orders["S5"].RefundConfirmed = true
	svc.Recheck(context.Background(), "S5")
	if fx.agreedCount() != 1 {
		t.Fatalf("want 1 agree, got %d", fx.agreedCount())
	}
}
