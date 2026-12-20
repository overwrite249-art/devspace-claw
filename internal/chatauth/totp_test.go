package chatauth

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1: the secret "12345678901234567890" and its
// eight-digit codes; six-digit codes are their last six digits.
var rfcSecret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"

func TestTOTPCodesAreRFC6238s(t *testing.T) {
	for _, tc := range []struct {
		unix int64
		code string
	}{
		{59, "94287082"},
		{1111111109, "07081804"},
		{1111111111, "14050471"},
		{1234567890, "89005924"},
		{2000000000, "69279037"},
		{20000000000, "65353130"},
	} {
		key, _ := totpBase32.DecodeString(rfcSecret)
		if got := hotp(key, uint64(tc.unix/30), 8); got != tc.code {
			t.Errorf("at %d: %s, want %s", tc.unix, got, tc.code)
		}
		step, ok := CheckTOTP(rfcSecret, tc.code[2:], time.Unix(tc.unix, 0), 0)
		if !ok || step != tc.unix/30 {
			t.Errorf("at %d the six-digit code %s is refused (%d, %v)", tc.unix, tc.code[2:], step, ok)
		}
	}
}

func TestATOTPCodeAllowsOneStepOfDriftAndNoReplay(t *testing.T) {
	at := time.Unix(1111111111, 0) // step 37037037, code 050471
	for _, tc := range []struct {
		name string
		now  time.Time
		used int64
		want bool
	}{
		{"on time", at, 0, true},
		{"30 s later", at.Add(30 * time.Second), 0, true},
		{"30 s early", at.Add(-30 * time.Second), 0, true},
		{"90 s later", at.Add(90 * time.Second), 0, false},
		{"used already", at, 37037037, false},
		{"an older step used", at, 37037036, true},
	} {
		if _, ok := CheckTOTP(rfcSecret, "050471", tc.now, tc.used); ok != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, ok, tc.want)
		}
	}
	for _, code := range []string{"", "05047", "0504711", "abcdef", "050 471x"} {
		if _, ok := CheckTOTP(rfcSecret, code, at, 0); ok {
			t.Errorf("%q accepted", code)
		}
	}
	if _, ok := CheckTOTP(rfcSecret, " 050 471 ", at, 0); !ok {
		t.Error("a code typed with spaces is refused")
	}
	if _, ok := CheckTOTP("not base32!", "050471", at, 0); ok {
		t.Error("a damaged secret accepted a code")
	}
}

func TestATOTPSecretIsFreshAndItsURIComplete(t *testing.T) {
	a, err := NewTOTPSecret()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewTOTPSecret()
	if a == b || len(a) != 32 {
		t.Errorf("secrets %q, %q: want two different 32-letter ones", a, b)
	}
	uri := TOTPURI(a, "Mike's phone")
	for _, part := range []string{"otpauth://totp/devspace:Mike%27s%20phone?", "secret=" + a, "issuer=devspace", "digits=6", "period=30", "algorithm=SHA1"} {
		if !strings.Contains(uri, part) {
			t.Errorf("%s lacks %s", uri, part)
		}
	}
}
