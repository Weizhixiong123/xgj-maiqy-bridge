# xgj-maiqy-bridge

闲管家开放平台 ↔ maiqy（卡速售 2.0）上游的桥接服务（Go，零第三方依赖）。

适用于**闲管家自动发货（虚拟货源对接卡速售）+ 麦当劳代下**等点餐链接场景：

**接收闲管家退款推送 → 查询闲管家售后详情 → 查询卡速售关联订单 → 自动向卡速售撤单核实 → 撤成退回余额则自动同意闲鱼退款，撤单失败则通知人工或自动拒绝退款**。

## 目录

```
cmd/bridge/            入口，HTTP 服务 /webhook/xgj/order 与 /webhook/maiqy/*
internal/config/       环境变量 / .env
internal/xgj/          闲管家签名、客户端、订单/售后接口与状态枚举
internal/upstream/     上游接口定义；maiqy.go（卡速售 2.0，兼容 -00 子单号）、mock.go
internal/rules/        退款决策（纯函数 + 单元测试）
internal/service/      编排：幂等（按 refund_no）、撤单、同意/拒绝退款、重试、通知
internal/store/        幂等 + 审计日志（JSON 文件）
internal/notify/       企业微信 / 钉钉机器人
```

## 退款规则

| 场景 | 动作 |
|---|---|
| 未发货 + 仅退款 + 上游未提交/失败/已撤单 | 调用 `/api/open/trade/refund/operate/agree` 自动同意退款 |
| 未发货 + 仅退款 + 上游处理中/成功 | 先撤上游，**确认撤单成功**后再自动同意退款 |
| 已发货 + 仅退款 + 上游处理中/成功（`TRY_CANCEL_AFTER_SHIP=true`） | 先向卡速售撤单：未点餐撤成则自动同意退款；已点餐撤失败则按 `AUTO_REFUSE_ON_CANCEL_FAIL` 通知人工或自动拒绝退款 |
| 已发货 + 仅退款 + 上游已撤单/已退款 | 自动同意退款 |
| 已发货 + 上游查不到关联单 | 人工审核（避免囤卡订单误退） |
| 退货退款（`refund_type=2`）或待收货/待确认退货地址 | 人工审核（退货退款需下发地址与核实物流） |
| 上游状态查不到 / 部分退款 | 重试或转人工 |
| 未申请退款 + 未发货 + 上游失败/取消 | 通知人工联系买家申请退款（开放平台无主动关单接口） |

## 关键配置开关（`.env`）

- `AUTO_REFUND_ENABLED=false`（默认）：观察模式，只判断并推送通知，不动钱、不撤单、不拒退。确认无误后再改为 `true`。
- `TRY_CANCEL_AFTER_SHIP=true`（默认）：已发货收到仅退款自动向卡速售发起撤单（麦当劳代下开启）。
- `AUTO_REFUSE_ON_CANCEL_FAIL=false`（默认）：卡速售明确撤单失败（买家已点餐出餐）时只发通知由人工去闲鱼拒绝；设为 `true` 则自动调用闲管家拒绝退款接口。
- 配置 `XGJ_APP_SECRET` 后默认开启推送验签（`XGJ_VERIFY_PUSH=true`）。

## Docker Compose 部署（推荐）

本项目仅依赖 Go 标准库，构建镜像时不需要下载任何第三方包。

1. 将整个项目目录上传到云服务器（如 `/opt/xgj-maiqy-bridge`），复制并填写配置：
   ```bash
   cp .env.example .env
   nano .env
   ```
2. 启动服务（首次构建并后台运行）：
   ```bash
   docker compose up -d --build
   ```
3. 常用运维命令：
   ```bash
   docker compose ps                  # 查看运行与健康状态
   docker compose logs -f bridge      # 查看实时日志
   docker compose restart bridge      # 修改 .env 后重启（或 up -d）
   ```
4. 建议前置 **Nginx / 宝塔 / Caddy** 配置 HTTPS 反向代理到 `127.0.0.1:8080`（`.env` 中可设 `HOST_PORT=127.0.0.1:8080`），然后将以下地址分别填入两端后台：
   - 闲管家订单推送：`https://你的域名/webhook/xgj/order`
   - 卡速售撤单回调（`.env` 的 `MAIQY_CLOSE_CALLBACK_URL`）：`https://你的域名/webhook/maiqy/close`
   - 卡速售订单异步回调（可选）：`https://你的域名/webhook/maiqy/order`

## 本地开发运行

```powershell
copy .env.example .env   # 填写配置
go test ./...
go run ./cmd/bridge
```

## 闲管家与卡速售对接注意

- 需订购闲管家 **ERP 专业版或铂金版**，并在开放平台创建**自研进销存类型应用**（应用需上线）。
- 推送接口要求 **3 秒内返回**，且响应 JSON 必须同时包含 `result`（`"success"`）与 `msg` 字段。
- 闲管家虚拟货源对接卡速售时，卡速售 `external_orderno` 可能带 `-00`、`-01` 子单后缀，本服务已自动兼容并在多子单全部撤单成功后才执行退款。
- 幂等键包含闲管家售后单号 `refund_no`，避免同一笔售后重复处理，同时支持买家取消后二次申请退款。
