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
	mu            sync.Mutex
	hasCreds      bool
	refunds       map[string]*xgj.RefundDetail
	agreedCalls   []string
	refuseReasons []string
	refusedCalls  []xgj.RefuseRefundReq
	refuseErr     error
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

func (f *fakeXgj) RefuseReasons(_ context.Context, _ string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.refuseReasons) > 0 {
		return f.refuseReasons, nil
	}
	return []string{"买家已消费", "未沟通协商一致"}, nil
}

func (f *fakeXgj) RefuseRefund(_ context.Context, req xgj.RefuseRefundReq) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuseErr != nil {
		return f.refuseErr
	}
	f.refusedCalls = append(f.refusedCalls, req)
	return nil
}

func (f *fakeXgj) agreedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.agreedCalls)
}

func (f *fakeXgj) refusedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.refusedCalls)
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

	// 未开启 TryCancelAfterShip 时，已发货 + 上游成功 -> 人工审核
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
	if st.Events["ORD3:rf:RF3:1"].Result != "manual" || st.Events["ORD4:rf:RF4:1"].Result != "manual" {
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

func TestMcDonaldsShippedCancelSuccessThenAutoRefund(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	svc.TryCancelAfterShip = true

	fx.refunds["MC1"] = &xgj.RefundDetail{
		RefundNo: "RF_MC1", OrderNo: "MC1", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied, ApplyAmount: 1990,
	}
	fu.orders["MC1"] = &upstream.Order{OrderNo: "MC1", State: upstream.StateSuccess}

	// 已发货申请仅退款 -> 先发上游撤单并进入 retrying
	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "MC1", OrderStatus: xgj.OrderShipped, RefundStatus: xgj.RefundApplied})
	if fx.agreedCount() != 0 || len(st.Pending("MC1")) != 1 {
		t.Fatalf("want pending cancel, agreed=%d pending=%d", fx.agreedCount(), len(st.Pending("MC1")))
	}

	// 卡速售回调通知撤单成功（带 -00 子单号）
	fu.orders["MC1"].State = upstream.StateCancelled
	svc.HandleCloseCallback(context.Background(), "MC1-00", "2", "撤单成功")
	if fx.agreedCount() != 1 || st.Events["MC1:rf:RF_MC1:1"].Result != "done" {
		t.Fatalf("want auto agree after cancel success, agreed=%d event=%+v", fx.agreedCount(), st.Events["MC1:rf:RF_MC1:1"])
	}
}

func TestMcDonaldsCloseCallbackFailedManual(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	svc.TryCancelAfterShip = true
	svc.AutoRefuseOnCancelFail = false

	fx.refunds["MC2"] = &xgj.RefundDetail{
		RefundNo: "RF_MC2", OrderNo: "MC2", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied,
	}
	fu.orders["MC2"] = &upstream.Order{OrderNo: "MC2", State: upstream.StateSuccess}

	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "MC2", OrderStatus: xgj.OrderShipped, RefundStatus: xgj.RefundApplied})
	// 撤单回调明确失败（close_status=3）
	svc.HandleCloseCallback(context.Background(), "MC2-00", "3", "已点餐出餐")

	if fx.agreedCount() != 0 || fx.refusedCount() != 0 {
		t.Fatalf("must not agree or refuse, agreed=%d refused=%d", fx.agreedCount(), fx.refusedCount())
	}
	if len(st.Pending("MC2")) != 0 || st.Events["MC2:rf:RF_MC2:1"].Result != "manual" {
		t.Fatalf("want manual and no pending, event=%+v", st.Events["MC2:rf:RF_MC2:1"])
	}
}

func TestMcDonaldsCancelRejectedAutoRefuse(t *testing.T) {
	svc, fx, fu, st := newTestSvc(t, true)
	svc.TryCancelAfterShip = true
	svc.AutoRefuseOnCancelFail = true
	svc.RefuseExplain = "买家已下单出餐，不支持退款"

	fx.refunds["MC3"] = &xgj.RefundDetail{
		RefundNo: "RF_MC3", OrderNo: "MC3", RefundType: xgj.RefundTypeMoneyOnly, RefundStatus: xgj.RefundApplied,
	}
	fu.orders["MC3"] = &upstream.Order{OrderNo: "MC3", State: upstream.StateSuccess}
	fu.cancel["MC3"] = &upstream.CancelResult{Rejected: true, Message: "该订单已核销点餐，无法撤单"}

	svc.HandlePush(context.Background(), xgj.PushPayload{OrderNo: "MC3", OrderStatus: xgj.OrderShipped, RefundStatus: xgj.RefundApplied})

	if fx.agreedCount() != 0 || fx.refusedCount() != 1 {
		t.Fatalf("want 1 refuse call, agreed=%d refused=%d", fx.agreedCount(), fx.refusedCount())
	}
	if fx.refusedCalls[0].RefuseReason != "未沟通协商一致" || fx.refusedCalls[0].RefuseExplain != "买家已下单出餐，不支持退款" {
		t.Fatalf("unexpected refuse req: %+v", fx.refusedCalls[0])
	}
	if st.Events["MC3:rf:RF_MC3:1"].Result != "done" {
		t.Fatalf("want done, got %+v", st.Events["MC3:rf:RF_MC3:1"])
	}
}
