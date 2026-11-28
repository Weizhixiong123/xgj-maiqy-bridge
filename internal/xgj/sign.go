package xgj

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"strconv"
	"strings"
)

func md5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}

// Sign 计算自研模式及推送签名：md5(appKey + "," + md5(body) + "," + timestamp + "," + appSecret)
func Sign(appKey, appSecret string, body []byte, timestamp int64) string {
	s := appKey + "," + md5Hex(body) + "," + strconv.FormatInt(timestamp, 10) + "," + appSecret
	return md5Hex([]byte(s))
}

// SignWithSeller 计算签名；若 sellerID 非空（商务对接模式），签名包含 sellerID：
// md5(appKey + "," + md5(body) + "," + timestamp + "," + sellerID + "," + appSecret)
func SignWithSeller(appKey, appSecret, sellerID string, body []byte, timestamp int64) string {
	if sellerID == "" {
		return Sign(appKey, appSecret, body, timestamp)
	}
	s := appKey + "," + md5Hex(body) + "," + strconv.FormatInt(timestamp, 10) + "," + sellerID + "," + appSecret
	return md5Hex([]byte(s))
}

// VerifySign 校验推送签名（推送接口无 seller_id，固定使用四段式签名，常量时间比较）。
func VerifySign(appKey, appSecret string, body []byte, timestamp int64, sign string) bool {
	want := Sign(appKey, appSecret, body, timestamp)
	return subtle.ConstantTimeCompare([]byte(want), []byte(strings.ToLower(sign))) == 1
}
