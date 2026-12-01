// Package service 编排：查售后详情 → 查上游 → 规则判断 → 执行 → 记录 → 通知。
package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"xgj-maiqy-bridge/internal/notify"
	"xgj-maiqy-bridge/internal/rules"
	"xgj-maiqy-bridge/internal/store"
	"xgj-maiqy-bridge/internal/upstream"
	"xgj-maiqy-bridge/internal/xgj"
)

// XgjAPI 抽象出闲管家客户端，便于测试替换。
type XgjAPI interface {
	HasCredentials() bool
	RefundDetail(ctx context.Context, orderNo string) (*xgj.RefundDetail, error)
	AgreeRefund(ctx context.Context, req xgj.AgreeRefundReq) error
	RefuseReasons(ctx context.Context, orderNo string) ([]string, error)
	RefuseRefund(ctx context.Context, req xgj.RefuseRefundReq) error
}

type RefundService struct {
	Xgj                    XgjAPI
	Upstream               upstream.Adapter
	Store                  *store.Store
	Notifier               *notify.Notifier
	AutoRefund             bool // false = 只判断 + 通知（dry-run）
	TryCancelAfterShip     bool // true = 已发货申请仅退款也向卡速售发起撤单
	AutoRefuseOnCancelFail bool // true = 上游撤单失败自动调闲管家拒绝退款
	RefuseReason           string
	RefuseExplain          string

	RetryMax      int
	RetryInterval time.Duration
}

func fallbackKey(orderNo string, os xgj.OrderStatus, rs xgj.RefundStatus) string {
	return fmt.Sprintf("%s:%d:%d", orderNo, os, rs)
}

func refundKey(orderNo, refundNo string, rs xgj.RefundStatus) string {
	return fmt.Sprintf("%s:rf:%s:%d", orderNo, refundNo, rs)
}

// HandlePush 处理一条闲管家订单推送（应在后台 goroutine 中调用）。
func (s *RefundService) HandlePush(ctx context.Context, p xgj.PushPayload) {
	if p.RefundStatus == xgj.RefundClosed || p.RefundStatus == xgj.RefundRejected {
		s.Store.ResetClosedMockEvents(p.OrderNo)
		log.Printf("[refund] %s refund ended (%s), reset mock state", p.OrderNo, p.RefundStatus)
		return
	}

	initEv := store.Event{
		OrderNo:      p.OrderNo,
		OrderStatus:  int(p.OrderStatus),
		RefundStatus: int(p.RefundStatus),
	}
	key := fallbackKey(p.OrderNo, p.OrderStatus, p.RefundStatus)

	if p.RefundStatus != xgj.RefundNone && s.Xgj.HasCredentials() {
		rd, err := s.Xgj.RefundDetail(ctx, p.OrderNo)
		if err != nil {
			log.Printf("[refund] query refund detail %s: %v", p.OrderNo, err)
			key = fmt.Sprintf("%s:detail_retry:%d:%d", p.OrderNo, p.OrderStatus, p.RefundStatus)
		} else if rd != nil {
			if rd.RefundStatus == xgj.RefundClosed || rd.RefundStatus == xgj.RefundRejected {
				log.Printf("[refund] %s latest refund %s already %s", p.OrderNo, rd.RefundNo, rd.RefundStatus)
				return
			}
			applyRefundDetail(&initEv, rd)
			if rd.RefundNo != "" {
				key = refundKey(p.OrderNo, rd.RefundNo, rd.RefundStatus)
			}
		}
	}

	ev, ok := s.Store.Claim(key, initEv)
	if !ok {
		log.Printf("[refund] skip %s (%s)", key, ev.Result)
		return
	}
	s.process(ctx, ev)
}

func applyRefundDetail(ev *store.Event, rd *xgj.RefundDetail) {
	ev.RefundNo = rd.RefundNo
	ev.RefundStatus = int(rd.RefundStatus)
	ev.RefundType = int(rd.RefundType)
	ev.ApplyAmount = rd.ApplyAmount
	ev.RefundReason = rd.RefundReason
}

// Recheck 上游状态有变化时，立即重新处理该订单的待重试事件。
func (s *RefundService) Recheck(ctx context.Context, orderNo string) {
	orderNo = upstream.BaseOrderNo(orderNo)
	for _, e := range s.Store.Pending(orderNo) {
		if ev, ok := s.Store.Claim(e.Key, e); ok {
			s.process(ctx, ev)
		}
	}
}

// HandleCloseCallback 处理卡速售撤单回调。
// 当 close_status == "3"（明确撤单失败）时先查上游确认聚合状态，确认非已撤单后立即触发拒退或人工通知。
func (s *RefundService) HandleCloseCallback(ctx context.Context, orderNo, closeStatus, hints string) {
	orderNo = upstream.BaseOrderNo(orderNo)
	if closeStatus != "3" {
		s.Recheck(ctx, orderNo)
		return
	}

	upOrder, err := s.Upstream.Query(ctx, orderNo)
	if err == nil && upOrder != nil && upOrder.State == upstream.StateCancelled {
		s.Recheck(ctx, orderNo)
		return
	}

	for _, e := range s.Store.Pending(orderNo) {
		ev, ok := s.Store.Claim(e.Key, e)
		if !ok {
			continue
		}
		if err == nil && upOrder != nil && upOrder.State == upstream.StatePartial {
			ev.Reason = "上游部分退款（多子单仅部分撤单成功）"
			s.finish(ev, "manual")
			s.Notifier.Sendf(ctx, "【需人工审核】%s\n原因：%s", orderSummary(ev), ev.Reason)
			continue
		}
		msg := "上游撤单失败"
		if hints != "" && hints != "<nil>" {
			msg = "上游撤单失败: " + hints
		}
		s.onCancelRejected(ctx, ev, msg)
	}
}

// ResumePending 启动时恢复未完成的事件。
func (s *RefundService) ResumePending(ctx context.Context) {
	for _, e := range s.Store.AllPending() {
		if ev, ok := s.Store.Claim(e.Key, e); ok {
			go s.process(ctx, ev)
		}
	}
}

func (s *RefundService) process(ctx context.Context, ev *store.Event) {
	ev.Attempts++
	orderNo := ev.OrderNo

	// 若之前查询售后详情失败，重试时先补查；拿到 refund_no 后切换到正式幂等键
	if s.Xgj.HasCredentials() && ev.RefundStatus != int(xgj.RefundNone) && ev.RefundNo == "" {
		rd, err := s.Xgj.RefundDetail(ctx, orderNo)
		if err != nil {
			log.Printf("[refund] retry refund detail %s: %v", orderNo, err)
			ev.Reason = "查询闲管家售后详情失败: " + err.Error()
			s.retry(ctx, ev)
			return
		}
		if rd != nil && rd.RefundNo != "" {
			nextInit := *ev
			nextInit.Attempts = ev.Attempts - 1
			applyRefundDetail(&nextInit, rd)
			nextKey := refundKey(orderNo, rd.RefundNo, rd.RefundStatus)
			s.finish(ev, "done")
			nextEv, ok := s.Store.Claim(nextKey, nextInit)
			if !ok {
				log.Printf("[refund] skip migrated %s (%s)", nextKey, nextEv.Result)
				return
			}
			s.process(ctx, nextEv)
			return
		}
	}

	upOrder, err := s.Upstream.Query(ctx, orderNo)
	if err != nil {
		log.Printf("[refund] upstream query %s: %v", orderNo, err)
		upOrder = nil
	}

	d := rules.Decide(rules.Facts{
		OrderStatus:        xgj.OrderStatus(ev.OrderStatus),
		RefundStatus:       xgj.RefundStatus(ev.RefundStatus),
		RefundType:         xgj.RefundType(ev.RefundType),
		TryCancelAfterShip: s.TryCancelAfterShip,
		Upstream:           upOrder,
	})
	ev.Action, ev.Reason = d.Action.String(), d.Reason
	log.Printf("[refund] %s attempt=%d -> %s: %s", orderNo, ev.Attempts, d.Action, d.Reason)

	switch d.Action {
	case rules.ActionIgnore:
		s.finish(ev, "done")

	case rules.ActionManualReview:
		s.finish(ev, "manual")
		s.Notifier.Sendf(ctx, "【需人工审核】%s\n原因：%s", orderSummary(ev), d.Reason)

	case rules.ActionRetryLater:
		s.retry(ctx, ev)

	case rules.ActionAgreeRefund, rules.ActionCancelUpstreamThenRefund:
		if !s.AutoRefund {
			s.finish(ev, "dry_run")
			s.Notifier.Sendf(ctx, "【建议退款·未自动执行】%s\n动作：%s\n原因：%s", orderSummary(ev), d.Action, d.Reason)
			return
		}
		if d.Action == rules.ActionCancelUpstreamThenRefund {
			s.cancelUpstream(ctx, ev)
			return
		}
		s.refund(ctx, ev, d)
	}
}

// cancelUpstream 发起上游撤单。撤单是异步的：受理后进入重试，
// 等上游状态变成“已撤单”时，规则会给出“同意退款”，再执行退款；明确拒撤则触发拒退或人工通知。
func (s *RefundService) cancelUpstream(ctx context.Context, ev *store.Event) {
	if ev.CancelSent {
		s.retry(ctx, ev)
		return
	}
	res, err := s.Upstream.Cancel(ctx, ev.OrderNo)
	switch {
	case err != nil:
		// 网络/500 临时错误，走重试而非误判已点餐
		log.Printf("[refund] cancel upstream error %s: %v", ev.OrderNo, err)
		ev.Reason = "上游撤单请求异常: " + err.Error()
		s.retry(ctx, ev)
	case res.Rejected:
		s.onCancelRejected(ctx, ev, res.Message)
	case res.Confirmed:
		s.refund(ctx, ev, rules.Decision{Action: rules.ActionAgreeRefund, Reason: "上游已确认撤单"})
	case res.Accepted:
		ev.CancelSent = true
		s.Notifier.Sendf(ctx, "【已向上游撤单】%s\n等待撤单结果后再退款", orderSummary(ev))
		s.retry(ctx, ev)
	default:
		s.finish(ev, "manual")
		s.Notifier.Sendf(ctx, "【撤单未受理·未退款】%s\n%s", orderSummary(ev), res.Message)
	}
}

func (s *RefundService) onCancelRejected(ctx context.Context, ev *store.Event, msg string) {
	if !s.AutoRefund || !s.AutoRefuseOnCancelFail {
		s.finish(ev, "manual")
		s.Notifier.Sendf(ctx, "【撤单失败·未退款】%s\n上游返回：%s\n请前往闲鱼核实并拒绝退款", orderSummary(ev), msg)
		return
	}

	reason := s.pickRefuseReason(ctx, ev.OrderNo)
	explain := s.RefuseExplain
	if explain == "" {
		explain = msg
	}
	err := s.Xgj.RefuseRefund(ctx, xgj.RefuseRefundReq{
		OrderNo:       ev.OrderNo,
		RefuseReason:  reason,
		RefuseExplain: explain,
	})
	if err == nil {
		s.finish(ev, "done")
		s.Notifier.Sendf(ctx, "【已自动拒绝退款】%s\n上游撤单失败（%s），已在闲管家自动拒绝退款（原因：%s）", orderSummary(ev), msg, reason)
		return
	}
	s.finish(ev, "manual")
	s.Notifier.Sendf(ctx, "【自动拒绝失败·请手动拒绝】%s\n上游撤单失败（%s），调用闲管家拒绝接口报错：%v", orderSummary(ev), msg, err)
}

func (s *RefundService) pickRefuseReason(ctx context.Context, orderNo string) string {
	if s.RefuseReason != "" {
		return s.RefuseReason
	}
	reasons, err := s.Xgj.RefuseReasons(ctx, orderNo)
	if err != nil || len(reasons) == 0 {
		return "未沟通协商一致"
	}
	for _, r := range reasons {
		if r == "未沟通协商一致" {
			return r
		}
	}
	return reasons[0]
}

func (s *RefundService) refund(ctx context.Context, ev *store.Event, d rules.Decision) {
	err := s.Xgj.AgreeRefund(ctx, xgj.AgreeRefundReq{OrderNo: ev.OrderNo})
	switch {
	case err == nil:
		s.finish(ev, "done")
		s.Notifier.Sendf(ctx, "【已自动退款】%s\n原因：%s", orderSummary(ev), d.Reason)
	case errors.Is(err, xgj.ErrNoCredentials):
		s.finish(ev, "manual")
		s.Notifier.Sendf(ctx, "【请手动退款】%s\n上游已确认，可安全退款（未配置闲管家 AppKey/AppSecret）\n原因：%s", orderSummary(ev), d.Reason)
	default:
		s.finish(ev, "failed")
		s.Notifier.Sendf(ctx, "【退款接口失败】%s\n%v", orderSummary(ev), err)
	}
}

func (s *RefundService) retry(ctx context.Context, ev *store.Event) {
	if ev.Attempts >= s.RetryMax {
		s.finish(ev, "manual")
		s.Notifier.Sendf(ctx, "【重试耗尽·需人工】%s\n%s", orderSummary(ev), ev.Reason)
		return
	}
	s.finish(ev, "retrying")
	key, snapshot := ev.Key, *ev
	time.AfterFunc(s.RetryInterval, func() {
		if next, ok := s.Store.Claim(key, snapshot); ok {
			s.process(context.Background(), next)
		}
	})
}

func (s *RefundService) finish(ev *store.Event, result string) {
	ev.Result = result
	if err := s.Store.Save(ev); err != nil {
		log.Printf("[refund] save %s: %v", ev.Key, err)
	}
}

func orderSummary(ev *store.Event) string {
	var parts []string
	parts = append(parts, "订单 "+ev.OrderNo)
	if ev.RefundNo != "" {
		parts = append(parts, "售后单 "+ev.RefundNo)
	}
	if ev.ApplyAmount > 0 {
		parts = append(parts, fmt.Sprintf("申请金额 %.2f元", float64(ev.ApplyAmount)/100))
	}
	if ev.RefundReason != "" {
		parts = append(parts, "原因："+ev.RefundReason)
	}
	return strings.Join(parts, " | ")
}
