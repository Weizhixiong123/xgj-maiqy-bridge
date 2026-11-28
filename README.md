# xgj-maiqy-bridge

闲管家开放平台 ↔ maiqy（卡速售 2.0）上游的桥接服务（Go，零第三方依赖）。

当前实现：**接收闲管家订单推送 → 查询闲管家售后详情 → 查询上游状态 → 判断是否退款 → 执行或通知人工**。

## 目录

```
cmd/bridge/            入口，HTTP 服务 /webhook/xgj/order 与 /webhook/maiqy/*
internal/config/       环境变量 / .env
internal/xgj/          闲管家签名、客户端、订单/售后接口与状态枚举
internal/upstream/     上游接口定义；maiqy.go（卡速售 2.0）、mock.go（联调用）
internal/rules/        退款决策（纯函数 + 单元测试）
internal/service/      编排：幂等（按 refund_no）、撤单、退款、重试、通知
internal/store/        幂等 + 审计日志（JSON 文件）
internal/notify/       企业微信 / 钉钉机器人
```

## 退款规则

| 场景 | 动作 |
|---|---|
| 未发货 + 仅退款 + 上游未提交/失败/已撤单 | 调用 `/api/open/trade/refund/operate/agree` 自动同意退款 |
| 未发货 + 仅退款 + 上游处理中/成功 | 先撤上游，**确认撤单成功**后再自动同意退款 |
| 退货退款（`refund_type=2`）或待收货/待确认退货地址 | 人工审核（退货退款需下发地址与核实物流） |
| 已发货 + 上游已撤单/已退款 | 自动同意退款 |
| 已发货 + 其他情况 | 人工审核（卡速售无卡密核销查询接口） |
| 上游状态查不到 | 重试，超过次数转人工 |
| 未申请退款 + 未发货 + 上游失败/取消 | 通知人工联系买家申请退款（开放平台无主动关单接口） |

## 安全设计

- `AUTO_REFUND_ENABLED=false`（默认）：只判断 + 推送通知，不动钱。
- 配置 `XGJ_APP_SECRET` 后默认开启推送验签（`XGJ_VERIFY_PUSH=true`）。
- 上游撤单没有明确成功，**绝不退款**。
- 幂等键包含闲管家售后单号 `refund_no`，避免同一笔售后重复处理，同时支持买家取消后二次申请退款。

## 运行

```powershell
copy .env.example .env   # 填写配置
go test ./...
go run ./cmd/bridge
```

## 闲管家接入注意

- 需订购闲管家 **ERP 专业版或铂金版**，并在开放平台创建**自研进销存类型应用**（应用需上线）。
- 推送接口要求 **3 秒内返回**，且响应 JSON 必须同时包含 `result`（`"success"`）与 `msg` 字段。
- 接口调用与推送请求体均使用压缩 JSON，中文与 URL 原样传参不转义。

## 状态

- [x] 闲管家签名、订单/售后枚举、推送字段与强校验应答（`internal/xgj/`、`cmd/bridge/main.go`）
- [x] 闲管家售后详情 `/api/open/trade/refund/detail` 与同意退款 `/api/open/trade/refund/operate/agree`
- [x] 卡速售查单 / 撤单 / 回调验签（`internal/upstream/maiqy.go`）
- [ ] 下单与发货流程（买家付款 → 卡速售下单 → `/api/open/trade/logistics/dummy/send` 发货）
