package xgj

import "testing"

func TestSignDeterministicAndVerify(t *testing.T) {
	body := []byte(`{"order_no":"123"}`)
	s1 := Sign("key", "secret", body, 1700000000)
	s2 := Sign("key", "secret", body, 1700000000)
	if s1 != s2 || len(s1) != 32 {
		t.Fatalf("bad sign: %q %q", s1, s2)
	}
	if !VerifySign("key", "secret", body, 1700000000, s1) {
		t.Fatal("verify should pass")
	}
	if !VerifySign("key", "secret", body, 1700000000, "C26C8A48809141F3DD80BD9B9DDB41EA"[0:0]+s1) {
		t.Fatal("verify should pass")
	}
	if VerifySign("key", "secret", body, 1700000001, s1) {
		t.Fatal("verify should fail with different timestamp")
	}
}

func TestSignOfficialDocExamples(t *testing.T) {
	// 来源：闲管家开放平台接入说明 doc-2686716.md
	appKey := "203413189371893"
	appSecret := "o9wl81dncmvby3ijpq7eur456zhgtaxs"
	ts := int64(1636087298)
	body := []byte(`{"product_id":"219530767978565"}`)

	got := Sign(appKey, appSecret, body, ts)
	want := "c26c8a48809141f3dd80bd9b9ddb41ea"
	if got != want {
		t.Fatalf("self-dev sign = %s, want %s", got, want)
	}
	if !VerifySign(appKey, appSecret, body, ts, "C26C8A48809141F3DD80BD9B9DDB41EA") {
		t.Fatal("verify should accept uppercase hex sign")
	}

	gotBiz := SignWithSeller(appKey, appSecret, "203413189371893", body, ts)
	wantBiz := "f31947b7a10b9c266a1115d11d334780"
	if gotBiz != wantBiz {
		t.Fatalf("business sign = %s, want %s", gotBiz, wantBiz)
	}
}
