// Package upstream 定义上游货源（maiqy 等）的适配接口。
package upstream

import "context"

type State int

const (
	StateUnknown      State = iota // 查询失败 / 状态不明
	StateNotSubmitted              // 还没向上游下单
	StateProcessing                // 上游处理中（含等待处理）
	StateSuccess                   // 上游已出卡 / 充值成功
	StateFailed                    // 上游失败
	StateCancelled                 // 上游已取消 / 已全额退款
	StatePartial                   // 上游部分退款（部分已出货）
)

func (s State) String() string {
	return [...]string{"未知", "未提交", "处理中", "成功", "失败", "已撤单", "部分退款"}[s]
}

type Order struct {
	OrderNo    string // 闲鱼订单号（作为上游外部单号 external_orderno）
	UpstreamID string // 上游订单号（ordersn）
	State      State
	// CardRedeemed 卡密是否已被核销；nil 表示上游无法判断
	CardRedeemed *bool
	// RefundConfirmed 上游已确认资金全额退回余额（卡速售 status 4/5 且 has_back_money ≥ total_price）
	RefundConfirmed bool
}

// 卡速售撤单回调 close_status。
const (
	CloseProcessing = 1 // 处理中
	CloseSuccess    = 2 // 撤单成功
	CloseFailed     = 3 // 撤单失败（如卡密已使用 / 已点餐出餐）
)

type CancelResult struct {
	// Confirmed 上游明确返回“已撤单 / 已作废”
	Confirmed bool
	// Accepted 撤单请求已受理，结果需等待回调或再次查询
	Accepted bool
	Message  string
}

type Adapter interface {
	Name() string
	Query(ctx context.Context, orderNo string) (*Order, error)
	Cancel(ctx context.Context, orderNo string) (*CancelResult, error)
}
