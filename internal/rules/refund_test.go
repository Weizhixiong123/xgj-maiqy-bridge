package rules

import (
	"testing"

	"xgj-maiqy-bridge/internal/upstream"
	"xgj-maiqy-bridge/internal/xgj"
)

func up(s upstream.State) *upstream.Order { return &upstream.Order{State: s} }

func boolp(b bool) *bool { return &b }

func TestDecide(t *testing.T) {
	cases := []struct {
		name string
		f    Facts
		want Action
	}{
		{"未发货+未提交上游+仅退款", Facts{xgj.OrderWaitShip, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, false, up(upstream.StateNotSubmitted)}, ActionAgreeRefund},
		{"未发货+上游失败+未知退款类型", Facts{xgj.OrderWaitShip, xgj.RefundApplied, xgj.RefundTypeUnknown, false, up(upstream.StateFailed)}, ActionAgreeRefund},
		{"未发货+上游处理中", Facts{xgj.OrderWaitShip, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, false, up(upstream.StateProcessing)}, ActionCancelUpstreamThenRefund},
		{"未发货+上游成功", Facts{xgj.OrderWaitShip, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, false, up(upstream.StateSuccess)}, ActionCancelUpstreamThenRefund},
		{"未发货+上游查询失败", Facts{xgj.OrderWaitShip, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, false, nil}, ActionRetryLater},
		{"未发货+退货退款", Facts{xgj.OrderWaitShip, xgj.RefundApplied, xgj.RefundTypeReturnGoods, false, up(upstream.StateNotSubmitted)}, ActionManualReview},
		{"已发货+上游成功+未开启已发货撤单", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, false, up(upstream.StateSuccess)}, ActionManualReview},
		{"已发货+上游成功+开启已发货撤单", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, up(upstream.StateSuccess)}, ActionCancelUpstreamThenRefund},
		{"已发货+上游处理中+开启已发货撤单", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, up(upstream.StateProcessing)}, ActionCancelUpstreamThenRefund},
		{"已发货+上游未提交(查不到单)+开启已发货撤单", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, up(upstream.StateNotSubmitted)}, ActionManualReview},
		{"已发货+卡密未核销", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, false, &upstream.Order{State: upstream.StateSuccess, CardRedeemed: boolp(false)}}, ActionCancelUpstreamThenRefund},
		{"已发货+卡密已核销", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, false, &upstream.Order{State: upstream.StateSuccess, CardRedeemed: boolp(true)}}, ActionManualReview},
		{"已发货+上游失败", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, up(upstream.StateFailed)}, ActionManualReview},
		{"已发货+上游不明", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, nil}, ActionRetryLater},
		{"交易成功后申请", Facts{xgj.OrderSuccess, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, up(upstream.StateSuccess)}, ActionManualReview},
		{"无退款+上游失败+未发货", Facts{xgj.OrderWaitShip, xgj.RefundNone, xgj.RefundTypeUnknown, true, up(upstream.StateFailed)}, ActionManualReview},
		{"无退款+上游已取消+未发货", Facts{xgj.OrderWaitShip, xgj.RefundNone, xgj.RefundTypeUnknown, true, up(upstream.StateCancelled)}, ActionManualReview},
		{"未发货+上游部分退款", Facts{xgj.OrderWaitShip, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, up(upstream.StatePartial)}, ActionManualReview},
		{"已发货+上游已撤单", Facts{xgj.OrderShipped, xgj.RefundApplied, xgj.RefundTypeMoneyOnly, true, up(upstream.StateCancelled)}, ActionAgreeRefund},
		{"买家已退货待收货", Facts{xgj.OrderShipped, xgj.RefundBuyerReturned, xgj.RefundTypeReturnGoods, true, up(upstream.StateSuccess)}, ActionManualReview},
		{"待确认退货地址", Facts{xgj.OrderShipped, xgj.RefundWaitConfirmAddr, xgj.RefundTypeReturnGoods, true, up(upstream.StateSuccess)}, ActionManualReview},
		{"无退款+正常", Facts{xgj.OrderWaitShip, xgj.RefundNone, xgj.RefundTypeUnknown, true, up(upstream.StateProcessing)}, ActionIgnore},
		{"退款已成功", Facts{xgj.OrderRefunded, xgj.RefundSuccess, xgj.RefundTypeMoneyOnly, true, nil}, ActionIgnore},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := Decide(c.f)
			if got.Action != c.want {
				t.Fatalf("got %v (%s), want %v", got.Action, got.Reason, c.want)
			}
		})
	}
}
