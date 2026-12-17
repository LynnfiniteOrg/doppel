package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

var b64 = base64.RawURLEncoding

func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	if b, err := b64.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

var keySeed = []byte("doppel fake web push subscription keys v1")

func subscriptionKeys(n int) (*ecdh.PrivateKey, []byte) {
	for attempt := 0; ; attempt++ {
		m := hmac.New(sha256.New, keySeed)
		fmt.Fprintf(m, "subscription %d key %d", n, attempt)
		if k, err := ecdh.P256().NewPrivateKey(m.Sum(nil)); err == nil {
			a := hmac.New(sha256.New, keySeed)
			fmt.Fprintf(a, "subscription %d auth", n)
			return k, a.Sum(nil)[:16]
		}
	}
}

func hkdfExtract(salt, ikm []byte) []byte {
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	return prk
}

func hkdfExpand(prk []byte, info []byte, n int) []byte {
	out, err := hkdf.Expand(sha256.New, prk, string(info), n)
	if err != nil {
		panic(err)
	}
	return out
}

func recordNonce(base []byte, i uint64) []byte {
	nonce := bytes.Clone(base)
	var idx [8]byte
	binary.BigEndian.PutUint64(idx[:], i)
	for j := range idx {
		nonce[4+j] ^= idx[j]
	}
	return nonce
}

func openRecord(cek, nonce, record []byte) ([]byte, error) {
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, record, nil)
}

func decryptAES128GCM(priv *ecdh.PrivateKey, auth, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("the body is shorter than the aes128gcm header (21 octets)")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if len(body) < 21+idlen {
		return nil, errors.New("the body is shorter than its aes128gcm header says")
	}
	keyid, records := body[21:21+idlen], body[21+idlen:]
	if rs < 18 {
		return nil, fmt.Errorf("the aes128gcm record size %d is below the minimum of 18", rs)
	}
	asPub, err := ecdh.P256().NewPublicKey(keyid)
	if err != nil {
		return nil, fmt.Errorf("the aes128gcm keyid is not an uncompressed P-256 public key (%d octets): %v", len(keyid), err)
	}
	secret, err := priv.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	keyInfo := append(append([]byte("WebPush: info\x00"), priv.PublicKey().Bytes()...), keyid...)
	ikm := hkdfExpand(hkdfExtract(auth, secret), keyInfo, 32)
	prk := hkdfExtract(salt, ikm)
	cek := hkdfExpand(prk, []byte("Content-Encoding: aes128gcm\x00"), 16)
	nonce := hkdfExpand(prk, []byte("Content-Encoding: nonce\x00"), 12)

	if len(records) == 0 {
		return nil, errors.New("the aes128gcm body has no records")
	}
	var out []byte
	for i := uint64(0); len(records) > 0; i++ {
		n := min(int(rs), len(records))
		last := n == len(records)
		if n <= 16 {
			return nil, fmt.Errorf("aes128gcm record %d is too short", i)
		}
		plain, err := openRecord(cek, recordNonce(nonce, i), records[:n])
		if err != nil {
			return nil, fmt.Errorf("aes128gcm record %d does not decrypt with the subscription's keys: %v", i, err)
		}
		end := len(plain) - 1
		for end >= 0 && plain[end] == 0 {
			end--
		}
		if end < 0 {
			return nil, fmt.Errorf("aes128gcm record %d has no padding delimiter", i)
		}
		if want := map[bool]byte{true: 2, false: 1}[last]; plain[end] != want {
			return nil, fmt.Errorf("aes128gcm record %d has padding delimiter %d, want %d", i, plain[end], want)
		}
		out = append(out, plain[:end]...)
		records = records[n:]
	}
	return out, nil
}

func decryptAESGCM(priv *ecdh.PrivateKey, auth []byte, salt, dh []byte, rs int, body []byte) ([]byte, error) {
	if len(salt) != 16 {
		return nil, fmt.Errorf("the Encryption salt is %d octets, want 16", len(salt))
	}
	if rs <= 2 {
		return nil, fmt.Errorf("the Encryption rs %d must be greater than 2", rs)
	}
	asPub, err := ecdh.P256().NewPublicKey(dh)
	if err != nil {
		return nil, fmt.Errorf("the Crypto-Key dh is not an uncompressed P-256 public key: %v", err)
	}
	secret, err := priv.ECDH(asPub)
	if err != nil {
		return nil, err
	}
	ikm := hkdfExpand(hkdfExtract(auth, secret), []byte("Content-Encoding: auth\x00"), 32)
	lp := func(b []byte) []byte { return append([]byte{byte(len(b) >> 8), byte(len(b))}, b...) }
	context := append(append([]byte("P-256\x00"), lp(priv.PublicKey().Bytes())...), lp(dh)...)
	prk := hkdfExtract(salt, ikm)
	cek := hkdfExpand(prk, append([]byte("Content-Encoding: aesgcm\x00"), context...), 16)
	nonce := hkdfExpand(prk, append([]byte("Content-Encoding: nonce\x00"), context...), 12)

	size := rs + 16
	if len(body) == 0 {
		return nil, errors.New("the aesgcm body is empty")
	}
	var out []byte
	for i := uint64(0); len(body) > 0; i++ {
		n := min(size, len(body))
		if n == size && n == len(body) {
			return nil, errors.New("the aesgcm body is truncated (its last record is full)")
		}
		if n <= 16 {
			return nil, fmt.Errorf("aesgcm record %d is too short", i)
		}
		plain, err := openRecord(cek, recordNonce(nonce, i), body[:n])
		if err != nil {
			return nil, fmt.Errorf("aesgcm record %d does not decrypt with the subscription's keys: %v", i, err)
		}
		pad := int(binary.BigEndian.Uint16(plain))
		if 2+pad > len(plain) {
			return nil, fmt.Errorf("aesgcm record %d: padding exceeds the record", i)
		}
		for _, b := range plain[2 : 2+pad] {
			if b != 0 {
				return nil, fmt.Errorf("aesgcm record %d: padding is not zeros", i)
			}
		}
		out = append(out, plain[2+pad:]...)
		body = body[n:]
	}
	return out, nil
}

type vapidClaims struct {
	Aud string `json:"aud"`
	Exp int64  `json:"exp"`
	Sub string `json:"sub"`
}

const maxVAPIDLifetime = 24 * time.Hour

func verifyVAPID(token string, k []byte, origin string, now time.Time) (*vapidClaims, error) {
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), k)
	if err != nil {
		return nil, fmt.Errorf("the VAPID public key k is not an uncompressed P-256 point: %v", err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("the VAPID token is not a JWT")
	}
	hb, err := decodeB64(parts[0])
	if err != nil {
		return nil, errors.New("the VAPID JWT header is not base64url")
	}
	var header struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hb, &header) != nil {
		return nil, errors.New("the VAPID JWT header is not JSON")
	}
	if header.Alg != "ES256" {
		return nil, fmt.Errorf("the VAPID JWT is signed with %q; VAPID requires ES256", header.Alg)
	}
	sig, err := decodeB64(parts[2])
	if err != nil || len(sig) != 64 {
		return nil, errors.New("the VAPID JWT signature is not a 64-octet ES256 signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, sum[:], r, s) {
		return nil, errors.New("the VAPID JWT signature does not verify with k")
	}
	pb, err := decodeB64(parts[1])
	if err != nil {
		return nil, errors.New("the VAPID JWT claims are not base64url")
	}
	var c vapidClaims
	if json.Unmarshal(pb, &c) != nil {
		return nil, errors.New("the VAPID JWT claims are not JSON with a string aud and a numeric exp")
	}
	if c.Aud != origin {
		return nil, fmt.Errorf("the VAPID JWT aud %q is not this push service's origin %q", c.Aud, origin)
	}
	if c.Exp == 0 {
		return nil, errors.New("the VAPID JWT has no exp")
	}
	if c.Exp <= now.Unix() {
		return nil, fmt.Errorf("the VAPID JWT expired at %s (now %s)", time.Unix(c.Exp, 0).UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	if time.Unix(c.Exp, 0).Sub(now) > maxVAPIDLifetime {
		return nil, fmt.Errorf("the VAPID JWT exp %s is more than 24 hours after now (%s)", time.Unix(c.Exp, 0).UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	return &c, nil
}

func parseP256(b []byte) (*ecdh.PublicKey, error) { return ecdh.P256().NewPublicKey(b) }

func senderKey(encoding string, cryptoKey []string, body []byte) []byte {
	switch encoding {
	case "aes128gcm":
		if len(body) >= 21 && len(body) >= 21+int(body[20]) {
			return body[21 : 21+int(body[20])]
		}
	case "aesgcm":
		if b, err := decodeB64(cryptoKeyParam(cryptoKey, "dh")); err == nil {
			return b
		}
	}
	return nil
}
