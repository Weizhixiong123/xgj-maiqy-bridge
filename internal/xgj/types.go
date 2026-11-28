package xgj

import (
	"encoding/json"
	"fmt"
)

// OrderStatus 订单状态（闲管家开放平台官方枚举）。
type OrderStatus int

const (
	OrderWaitPay  OrderStatus = 11 // 待付款
	OrderWaitShip OrderStatus = 12 // 待发货
	OrderShipped  OrderStatus = 21 // 已发货
	OrderSuccess  OrderStatus = 22 // 已完成
	OrderRefunded OrderStatus = 23 // 已退款
	OrderClosed   OrderStatus = 24 // 已关闭
)

func (s OrderStatus) String() string {
	switch s {
	case OrderWaitPay:
		return "待付款"
	case OrderWaitShip:
		return "待发货"
	case OrderShipped:
		return "已发货"
	case OrderSuccess:
		return "已完成"
	case OrderRefunded:
		return "已退款"
	case OrderClosed:
		return "已关闭"
	default:
		return fmt.Sprintf("未知(%d)", s)
	}
}

// RefundStatus 退款状态（闲管家开放平台官方枚举）。
type RefundStatus int

const (
	RefundNone            RefundStatus = 0 // 未申请退款
	RefundApplied         RefundStatus = 1 // 待商家处理（买家已申请退款）
	RefundAgreedWaitBack  RefundStatus = 2 // 待买家退货（卖家已同意退货）
	RefundBuyerReturned   RefundStatus = 3 // 待商家收货（买家已退货）
	RefundClosed          RefundStatus = 4 // 退款关闭
	RefundSuccess         RefundStatus = 5 // 退款成功
	RefundRejected        RefundStatus = 6 // 已拒绝退款
	RefundWaitConfirmAddr RefundStatus = 8 // 待确认退货地址
)

func (s RefundStatus) String() string {
	switch s {
	case RefundNone:
		return "未申请退款"
	case RefundApplied:
		return "待商家处理"
	case RefundAgreedWaitBack:
		return "待买家退货"
	case RefundBuyerReturned:
		return "待商家收货"
	case RefundClosed:
		return "退款关闭"
	case RefundSuccess:
		return "退款成功"
	case RefundRejected:
		return "已拒绝退款"
	case RefundWaitConfirmAddr:
		return "待确认退货地址"
	default:
		return fmt.Sprintf("未知(%d)", s)
	}
}

// RefundType 退款类型。
type RefundType int

const (
	RefundTypeUnknown     RefundType = 0 // 未知（未查询售后详情）
	RefundTypeMoneyOnly   RefundType = 1 // 仅退款
	RefundTypeReturnGoods RefundType = 2 // 退货退款
)

func (t RefundType) String() string {
	switch t {
	case RefundTypeMoneyOnly:
		return "仅退款"
	case RefundTypeReturnGoods:
		return "退货退款"
	default:
		return "未知"
	}
}

// Envelope 开放平台通用响应（code=0 表示成功）。
type Envelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// OrderGoods 订单商品信息（/api/open/order/detail）。
type OrderGoods struct {
	Quantity   int    `json:"quantity"`
	Price      int64  `json:"price"` // 单位：分
	ProductID  int64  `json:"product_id"`
	ItemID     int64  `json:"item_id"`
	OuterID    string `json:"outer_id"`
	SkuID      int64  `json:"sku_id"`
	SkuOuterID string `json:"sku_outer_id"`
	SkuText    string `json:"sku_text"`
	Title      string `json:"title"`
}

// Order 订单详情（/api/open/order/detail）。
type Order struct {
	OrderNo      string       `json:"order_no"`
	OrderType    int          `json:"order_type"`
	OrderStatus  OrderStatus  `json:"order_status"`
	TotalAmount  int64        `json:"total_amount"` // 单位：分
	PayAmount    int64        `json:"pay_amount"`   // 单位：分
	RefundStatus RefundStatus `json:"refund_status"`
	RefundAmount int64        `json:"refund_amount"` // 单位：分
	ConsignType  int          `json:"consign_type"`  // 1 物流发货, 2 虚拟发货
	BuyerNick    string       `json:"buyer_nick"`
	SellerEID    string       `json:"seller_eid"`
	SellerName   string       `json:"seller_name"`
	Goods        OrderGoods   `json:"goods"`
}

// RefundDetail 售后订单详情（/api/open/trade/refund/detail）。
type RefundDetail struct {
	RefundNo      string       `json:"refund_no"`
	OrderNo       string       `json:"order_no"`
	SellerEID     string       `json:"seller_eid"`
	SellerName    string       `json:"seller_name"`
	GoodsStatus   int          `json:"goods_status"`
	RefundType    RefundType   `json:"refund_type"`
	RefundStatus  RefundStatus `json:"refund_status"`
	RefundAmount  int64        `json:"refund_amount"` // 订单已退款总金额（分）
	ApplyAmount   int64        `json:"apply_amount"`  // 当前申请退款金额（分）
	RefundTime    int64        `json:"refund_time"`
	ApplyTime     int64        `json:"apply_time"`
	TimeoutTime   int64        `json:"timeout_time"`
	TimeoutStatus int          `json:"timeout_status"`
	TimeoutType   int          `json:"timeout_type"`
	WaybillNo     string       `json:"waybill_no"`
	ExpressCode   string       `json:"express_code"`
	RejectTime    int64        `json:"reject_time"`
	RefundReason  string       `json:"refund_reason"`
}

// ReturnAddress 同意退货退款时的收货地址。
type ReturnAddress struct {
	Address    string `json:"address,omitempty"`
	ProvName   string `json:"prov_name,omitempty"`
	CityName   string `json:"city_name,omitempty"`
	AreaName   string `json:"area_name,omitempty"`
	DistrictID int32  `json:"district_id,omitempty"`
	Mobile     string `json:"mobile,omitempty"`
	Name       string `json:"name,omitempty"`
}

// AgreeRefundReq 同意退款请求（/api/open/trade/refund/operate/agree）。
type AgreeRefundReq struct {
	OrderNo       string         `json:"order_no"`
	ReturnAddress *ReturnAddress `json:"return_address,omitempty"`
	ReturnExplain string         `json:"return_explain,omitempty"`
}

// RefuseImage 拒绝退款举证图片。
type RefuseImage struct {
	Size   int32  `json:"size"`
	Src    string `json:"src"`
	Width  int32  `json:"width,omitempty"`
	Height int32  `json:"height,omitempty"`
}

// RefuseRefundReq 拒绝退款请求（/api/open/trade/refund/operate/refused）。
type RefuseRefundReq struct {
	OrderNo       string        `json:"order_no"`
	RefuseReason  string        `json:"refuse_reason"`
	RefuseExplain string        `json:"refuse_explain,omitempty"`
	RefuseImages  []RefuseImage `json:"refuse_images,omitempty"`
}

// PushPayload 闲管家订单推送通知报文。
type PushPayload struct {
	SellerID      int64           `json:"seller_id"`
	UserName      string          `json:"user_name"`
	OrderNo       string          `json:"order_no"`
	OrderType     int32           `json:"order_type"`
	OrderStatus   OrderStatus     `json:"order_status"`
	RefundStatus  RefundStatus    `json:"refund_status"`
	ModifyTime    int64           `json:"modify_time"`
	ProductID     int64           `json:"product_id"`
	ItemID        int64           `json:"item_id"`
	AddressStatus int32           `json:"address_status"`
	Raw           json.RawMessage `json:"-"`
}

// PushResp 闲管家推送响应报文（强校验要求同时返回 result 和 msg）。
type PushResp struct {
	Result string `json:"result"` // success | fail
	Msg    string `json:"msg"`
}
