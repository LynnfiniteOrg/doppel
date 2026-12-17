package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const (
	rfcPlaintext = "When I grow up, I want to be a watermelon"
	rfcASPublic  = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	rfcASPrivate = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcUAPublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcUAPrivate = "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"
	rfcSalt      = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcAuth      = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcECDH      = "kyrL1jIIOHEzg3sM2ZWRHDRB62YACZhhSlknJ672kSs"
	rfcPRKKey    = "Snr3JMxaHVDXHWJn5wdC52WjpCtd2EIEGBykDcZW32k"
	rfcIKM       = "S4lYMb_L0FxCeq0WhDx813KgSYqU26kOyzWUdsXYyrg"
	rfcPRK       = "09_eUZGrsvxChDCGRCdkLiDXrReGOEVeSCdCcPBSJSc"
	rfcCEK       = "oIhVW04MRdy2XN9CiKLxTg"
	rfcNonce     = "4h_95klXJ5E_qnoN"
	rfcHeader    = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	rfcCipher    = "8pfeW0KbunFT06SuDKoJH9Ql87S1QUrdirN6GcG7sFz1y1sqLgVi1VhjVkHsUoEsbI_0LpXMuGvnzQ"
)

const legacyBody = "4qwOLFm_mNy0vf1A8f3Bm6B5UD15y3aV_xZy14pixUhcPTIoZKHzq5i3dZ6PzqSMxBI_-VDUZ4jW04M"

func TestRFC8291Vector(t *testing.T) {
	ua, err := ecdh.P256().NewPrivateKey(mustB64(t, rfcUAPrivate))
	if err != nil {
		t.Fatal(err)
	}
	if got := b64.EncodeToString(ua.PublicKey().Bytes()); got != rfcUAPublic {
		t.Fatalf("ua_public %s", got)
	}
	as, _ := ecdh.P256().NewPublicKey(mustB64(t, rfcASPublic))
	secret, _ := ua.ECDH(as)
	auth, salt := mustB64(t, rfcAuth), mustB64(t, rfcSalt)

	prkKey := hkdfExtract(auth, secret)
	keyInfo := append(append([]byte("WebPush: info\x00"), mustB64(t, rfcUAPublic)...), mustB64(t, rfcASPublic)...)
	ikm := hkdfExpand(prkKey, keyInfo, 32)
	prk := hkdfExtract(salt, ikm)
	for name, pair := range map[string][2]string{
		"ecdh_secret": {b64.EncodeToString(secret), rfcECDH},
		"PRK_key":     {b64.EncodeToString(prkKey), rfcPRKKey},
		"IKM":         {b64.EncodeToString(ikm), rfcIKM},
		"PRK":         {b64.EncodeToString(prk), rfcPRK},
		"CEK":         {b64.EncodeToString(hkdfExpand(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)), rfcCEK},
		"NONCE":       {b64.EncodeToString(hkdfExpand(prk, []byte("Content-Encoding: nonce\x00"), 12)), rfcNonce},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s = %s, want %s", name, pair[0], pair[1])
		}
	}

	body := append(mustB64(t, rfcHeader), mustB64(t, rfcCipher)...)
	if len(body) != 86+len(rfcPlaintext)+1+16 {
		t.Fatalf("body is %d octets", len(body))
	}
	plain, err := decryptAES128GCM(ua, auth, body)
	if err != nil || string(plain) != rfcPlaintext {
		t.Fatalf("decrypt: %q, %v", plain, err)
	}

	asPriv, _ := ecdh.P256().NewPrivateKey(mustB64(t, rfcASPrivate))
	if got := encrypt128(t, asPriv, ua.PublicKey().Bytes(), auth, salt, []byte(rfcPlaintext), 4096); !bytes.Equal(got, body) {
		t.Fatalf("encrypt128 gives %s", b64.EncodeToString(got))
	}

	bad := bytes.Clone(body)
	bad[len(bad)-1] ^= 1
	if _, err := decryptAES128GCM(ua, auth, bad); err == nil {
		t.Fatal("a corrupted body decrypted")
	}
	if _, err := decryptAES128GCM(ua, make([]byte, 16), body); err == nil {
		t.Fatal("decrypted with the wrong auth secret")
	}
	if _, err := decryptAES128GCM(ua, auth, body[:50]); err == nil {
		t.Fatal("a truncated header decrypted")
	}
}

func TestAESGCMVector(t *testing.T) {
	ua, _ := ecdh.P256().NewPrivateKey(mustB64(t, rfcUAPrivate))
	plain, err := decryptAESGCM(ua, mustB64(t, rfcAuth), mustB64(t, rfcSalt), mustB64(t, rfcASPublic), 4096, mustB64(t, legacyBody))
	if err != nil || string(plain) != rfcPlaintext {
		t.Fatalf("decrypt: %q, %v", plain, err)
	}
	asPriv, _ := ecdh.P256().NewPrivateKey(mustB64(t, rfcASPrivate))
	if got := encryptLegacy(t, asPriv, ua.PublicKey().Bytes(), mustB64(t, rfcAuth), mustB64(t, rfcSalt), []byte(rfcPlaintext)); b64.EncodeToString(got) != legacyBody {
		t.Fatalf("encryptLegacy gives %s", b64.EncodeToString(got))
	}
	if _, err := decryptAESGCM(ua, mustB64(t, rfcAuth), mustB64(t, rfcSalt)[:8], mustB64(t, rfcASPublic), 4096, mustB64(t, legacyBody)); err == nil {
		t.Fatal("a short salt was accepted")
	}
}

func TestAES128GCMRecords(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	as, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth, salt := bytes.Repeat([]byte{7}, 16), bytes.Repeat([]byte{9}, 16)
	msg := []byte(strings.Repeat("watermelon ", 20))
	body := encrypt128(t, as, ua.PublicKey().Bytes(), auth, salt, msg, 64)
	plain, err := decryptAES128GCM(ua, auth, body)
	if err != nil || !bytes.Equal(plain, msg) {
		t.Fatalf("decrypt: %q, %v", plain, err)
	}
}

func TestSubscriptionKeysAreRepeatable(t *testing.T) {
	a, authA := subscriptionKeys(3)
	b, authB := subscriptionKeys(3)
	c, _ := subscriptionKeys(4)
	if !a.Equal(b) || !bytes.Equal(authA, authB) || a.Equal(c) || len(authA) != 16 {
		t.Fatal("subscription keys must depend on the number only")
	}
}

func TestVAPID(t *testing.T) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	k := vapidKey(key)
	now := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	good := signVAPID(t, key, map[string]any{"aud": StableURL, "exp": now.Add(12 * time.Hour).Unix(), "sub": "mailto:ops@example.com"})
	c, err := verifyVAPID(good, k, StableURL, now)
	if err != nil || c.Sub != "mailto:ops@example.com" {
		t.Fatalf("%v %v", c, err)
	}
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for name, tc := range map[string]struct {
		token string
		k     []byte
		want  string
	}{
		"wrong key":     {good, vapidKey(other), "does not verify"},
		"wrong aud":     {signVAPID(t, key, map[string]any{"aud": "https://fcm.googleapis.com", "exp": now.Add(time.Hour).Unix()}), k, "aud"},
		"expired":       {signVAPID(t, key, map[string]any{"aud": StableURL, "exp": now.Add(-time.Second).Unix()}), k, "expired"},
		"too long":      {signVAPID(t, key, map[string]any{"aud": StableURL, "exp": now.Add(25 * time.Hour).Unix()}), k, "24 hours"},
		"no exp":        {signVAPID(t, key, map[string]any{"aud": StableURL}), k, "no exp"},
		"not a JWT":     {"abc", k, "not a JWT"},
		"bad key bytes": {good, []byte{4, 1, 2}, "not an uncompressed"},
	} {
		if _, err := verifyVAPID(tc.token, tc.k, StableURL, now); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	h := b64.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	parts := strings.Split(good, ".")
	if _, err := verifyVAPID(h+"."+parts[1]+"."+parts[2], k, StableURL, now); err == nil || !strings.Contains(err.Error(), "ES256") {
		t.Fatalf("RS256: %v", err)
	}
}

func encrypt128(t *testing.T, as *ecdh.PrivateKey, uaPub, auth, salt, msg []byte, rs int) []byte {
	t.Helper()
	ua, err := ecdh.P256().NewPublicKey(uaPub)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := as.ECDH(ua)
	asPub := as.PublicKey().Bytes()
	ikm := hkdfExpand(hkdfExtract(auth, secret), append(append([]byte("WebPush: info\x00"), uaPub...), asPub...), 32)
	prk := hkdfExtract(salt, ikm)
	cek := hkdfExpand(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := hkdfExpand(prk, []byte("Content-Encoding: nonce\x00"), 12)
	out := append(bytes.Clone(salt), 0, 0, 0, 0, byte(len(asPub)))
	binary.BigEndian.PutUint32(out[16:20], uint32(rs))
	out = append(out, asPub...)
	chunk := rs - 17
	for i := 0; ; i++ {
		n := min(chunk, len(msg))
		last := n == len(msg)
		rec := append(bytes.Clone(msg[:n]), map[bool]byte{true: 2, false: 1}[last])
		out = append(out, seal(t, cek, recordNonce(nonce, uint64(i)), rec)...)
		msg = msg[n:]
		if last {
			return out
		}
	}
}

func encryptLegacy(t *testing.T, as *ecdh.PrivateKey, uaPub, auth, salt, msg []byte) []byte {
	t.Helper()
	ua, _ := ecdh.P256().NewPublicKey(uaPub)
	secret, _ := as.ECDH(ua)
	ikm := hkdfExpand(hkdfExtract(auth, secret), []byte("Content-Encoding: auth\x00"), 32)
	lp := func(b []byte) []byte { return append([]byte{byte(len(b) >> 8), byte(len(b))}, b...) }
	context := append(append([]byte("P-256\x00"), lp(uaPub)...), lp(as.PublicKey().Bytes())...)
	prk := hkdfExtract(salt, ikm)
	cek := hkdfExpand(prk, append([]byte("Content-Encoding: aesgcm\x00"), context...), 16)
	nonce := hkdfExpand(prk, append([]byte("Content-Encoding: nonce\x00"), context...), 12)
	return seal(t, cek, nonce, append([]byte{0, 0}, msg...))
}

func seal(t *testing.T, cek, nonce, plain []byte) []byte {
	t.Helper()
	block, _ := aesCipher(cek)
	return block.Seal(nil, nonce, plain, nil)
}

func vapidKey(k *ecdsa.PrivateKey) []byte {
	b, err := k.PublicKey.Bytes()
	if err != nil {
		panic(err)
	}
	return b
}

func signVAPID(t *testing.T, key *ecdsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256"})
	c, _ := json.Marshal(claims)
	input := b64.EncodeToString(h) + "." + b64.EncodeToString(c)
	sum := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + b64.EncodeToString(sig)
}

func aesCipher(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}
