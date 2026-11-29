// Package rules 退款决策：纯函数，不做任何 IO，方便测试。
package rules

import (
	"xgj-maiqy-bridge/internal/upstream"
	"xgj-maiqy-bridge/internal/xgj"
)

type Action int

const (
	ActionIgnore                   Action = iota // 不需要处理
	ActionAgreeRefund                            // 直接同意退款
	ActionCancelUpstreamThenRefund               // 先撤上游，确认成功后再退款
	ActionManualReview                           // 通知人工审核
	ActionRetryLater                             // 状态不明，稍后重试
)

func (a Action) String() string {
	return [...]string{"忽略", "同意退款", "先撤上游再退款", "人工审核", "稍后重试"}[a]
}

type Facts struct {
	OrderStatus  xgj.OrderStatus
	RefundStatus xgj.RefundStatus
	RefundType   xgj.RefundType
	Upstream     *upstream.Order // nil 表示上游查询失败
}

type Decision struct {
	Action Action
	Reason string
}

func Decide(f Facts) Decision {
	up := upstream.StateUnknown
	var redeemed *bool
	if f.Upstream != nil {
		up = f.Upstream.State
		redeemed = f.Upstream.CardRedeemed
	}

	// 买家没有申请退款：若未发货且上游失败/已撤单，提醒人工联系买家退款（开放平台无主动关单接口）
	if f.RefundStatus == xgj.RefundNone {
		if f.OrderStatus == xgj.OrderWaitShip && (up == upstream.StateFailed || up == upstream.StateCancelled) {
			return Decision{ActionManualReview, "上游未出货（" + up.String() + "），买家尚未申请退款，需联系买家申请退款或人工处理"}
		}
		return Decision{ActionIgnore, "无退款申请"}
	}

	// 退货流程中需要卖家收货/确认退货地址的节点，必须提醒人工避免超时自动退款
	if f.RefundStatus == xgj.RefundBuyerReturned || f.RefundStatus == xgj.RefundWaitConfirmAddr {
		return Decision{ActionManualReview, "售后状态为「" + f.RefundStatus.String() + "」，需人工及时处理避免超时"}
	}

	if f.RefundStatus != xgj.RefundApplied {
		return Decision{ActionIgnore, "退款状态无需处理"}
	}

	// 退货退款需要下发退货地址及核实物流，不自动同意
	if f.RefundType == xgj.RefundTypeReturnGoods {
		return Decision{ActionManualReview, "买家申请退货退款，需人工确认退货地址及实物状态"}
	}

	if up == upstream.StatePartial {
		return Decision{ActionManualReview, "上游部分退款（部分已出货），需人工审核"}
	}

	switch f.OrderStatus {
	case xgj.OrderWaitShip:
		switch up {
		case upstream.StateNotSubmitted, upstream.StateFailed, upstream.StateCancelled:
			return Decision{ActionAgreeRefund, "未发货，上游未出货（" + up.String() + "），可直接退款"}
		case upstream.StateProcessing, upstream.StateSuccess:
			return Decision{ActionCancelUpstreamThenRefund, "未发货但上游" + up.String() + "，需先撤上游"}
		default:
			return Decision{ActionRetryLater, "上游状态不明，暂不退款"}
		}

	case xgj.OrderShipped:
		// 已发货：以「卡速售撤单是否成功、钱是否退回余额」作为买家是否已使用（点餐）的判据。
		// 撤单会作废买家手里的卡密，所以必须明确是「仅退款」才自动撤单。
		if f.RefundType != xgj.RefundTypeMoneyOnly {
			return Decision{ActionManualReview, "已发货但退款类型未知（未查到售后详情），需人工审核"}
		}
		if redeemed != nil && *redeemed {
			return Decision{ActionManualReview, "已发货且卡密已核销，需人工审核"}
		}
		switch up {
		case upstream.StateUnknown:
			return Decision{ActionRetryLater, "已发货且上游状态不明，暂不退款"}
		case upstream.StateCancelled:
			if f.Upstream.RefundConfirmed {
				return Decision{ActionAgreeRefund, "已发货，卡速售撤单成功且资金已退回余额（买家未使用）"}
			}
			return Decision{ActionRetryLater, "卡速售订单已取消，但退款金额尚未确认到账，暂不退款"}
		case upstream.StateProcessing, upstream.StateSuccess:
			return Decision{ActionCancelUpstreamThenRefund, "已发货仅退款，先向卡速售撤单，撤单成功才退款"}
		default:
			return Decision{ActionManualReview, "已发货申请退款（上游" + up.String() + "），需人工审核"}
		}

	default:
		return Decision{ActionManualReview, "订单状态非待发货/已发货，需人工审核"}
	}
}
