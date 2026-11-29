// Package config 从环境变量（以及可选的 .env 文件）加载配置。
package config

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	ListenAddr string

	// 闲管家开放平台
	XgjBaseURL    string
	XgjAppKey     string
	XgjAppSecret  string
	XgjSellerID   string // 仅商务对接模式填写；自研进销存模式留空
	XgjVerifyPush bool   // 是否校验推送签名（配置 XGJ_APP_SECRET 后默认开启）

	// 上游
	Upstream              string // maiqy | mock
	MaiqyBaseURL          string // 卡速售平台域名
	MaiqyAppID            string // 接口 APPID（Header UserId）
	MaiqyAPIKey           string // 签名 apikey
	MaiqyCloseCallbackURL string // 撤单回调公网地址，如 https://你的域名/webhook/maiqy/close

	// 安全开关：false 时只做判断 + 通知，不真正调用退款 / 撤单接口
	AutoRefundEnabled bool

	// 卡速售撤单失败（买家已使用）时是否自动拒绝退款；false 只通知人工
	AutoRefuseEnabled bool
	XgjRefuseReason   string // 须为闲管家「拒绝原因」接口返回的选项之一
	XgjRefuseExplain  string

	// 重试
	RetryMax      int
	RetryInterval time.Duration

	// 通知
	NotifyWebhook string // 企业微信 / 钉钉机器人地址
	NotifyKind    string // wecom | dingtalk

	DataFile string
}

func Load() *Config {
	loadDotEnv(".env")
	appSecret := get("XGJ_APP_SECRET", "")
	// 若未显式设置 XGJ_VERIFY_PUSH，配置了 AppSecret 时默认开启推送验签
	verifyPush := getBool("XGJ_VERIFY_PUSH", appSecret != "")

	return &Config{
		ListenAddr:            get("LISTEN_ADDR", ":8080"),
		XgjBaseURL:            get("XGJ_BASE_URL", "https://open.goofish.pro"),
		XgjAppKey:             get("XGJ_APP_KEY", ""),
		XgjAppSecret:          appSecret,
		XgjSellerID:           get("XGJ_SELLER_ID", ""),
		XgjVerifyPush:         verifyPush,
		Upstream:              get("UPSTREAM", "mock"),
		MaiqyBaseURL:          get("MAIQY_BASE_URL", ""),
		MaiqyAppID:            get("MAIQY_APPID", ""),
		MaiqyAPIKey:           get("MAIQY_APIKEY", ""),
		MaiqyCloseCallbackURL: get("MAIQY_CLOSE_CALLBACK_URL", ""),
		AutoRefundEnabled:     getBool("AUTO_REFUND_ENABLED", false),
		AutoRefuseEnabled:     getBool("AUTO_REFUSE_ENABLED", false),
		XgjRefuseReason:       get("XGJ_REFUSE_REASON", ""),
		XgjRefuseExplain:      get("XGJ_REFUSE_EXPLAIN", "商品已使用（已点餐出餐），卡速售撤单失败，无法退款"),
		RetryMax:              getInt("RETRY_MAX", 5),
		RetryInterval:         time.Duration(getInt("RETRY_INTERVAL_SECONDS", 60)) * time.Second,
		NotifyWebhook:         get("NOTIFY_WEBHOOK", ""),
		NotifyKind:            get("NOTIFY_KIND", "wecom"),
		DataFile:              get("DATA_FILE", "data/store.json"),
	}
}

func get(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		return v
	}
	return def
}

func getBool(k string, def bool) bool {
	v, err := strconv.ParseBool(get(k, ""))
	if err != nil {
		return def
	}
	return v
}

func getInt(k string, def int) int {
	v, err := strconv.Atoi(get(k, ""))
	if err != nil {
		return def
	}
	return v
}

// loadDotEnv 读取简单的 KEY=VALUE 文件；已存在的环境变量优先。
func loadDotEnv(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			os.Setenv(k, v)
		}
	}
}
