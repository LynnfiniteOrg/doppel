package oidc

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"strings"
	"sync"
)

//go:embed signing-key.pem
var signingKeyPEM []byte

const KeyID = "doppel-oidc-1"

var signingKey = sync.OnceValue(func() *rsa.PrivateKey {
	block, _ := pem.Decode(signingKeyPEM)
	if block == nil {
		panic("oidc: bad signing key")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		panic("oidc: " + err.Error())
	}
	return k.(*rsa.PrivateKey)
})

var b64 = base64.RawURLEncoding

func jwks() map[string]any {
	pub := signingKey().PublicKey
	return map[string]any{"keys": []any{map[string]any{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": KeyID,
		"n": b64.EncodeToString(pub.N.Bytes()), "e": b64.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}}}
}

func sign(claims map[string]any) string {
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": KeyID, "typ": "JWT"})
	payload, _ := json.Marshal(claims)
	input := b64.EncodeToString(header) + "." + b64.EncodeToString(payload)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(nil, signingKey(), crypto.SHA256, sum[:])
	if err != nil {
		panic("oidc: " + err.Error())
	}
	return input + "." + b64.EncodeToString(sig)
}

func verify(token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("not a JWT")
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("bad signature encoding")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&signingKey().PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		return nil, errors.New("not signed by this provider")
	}
	payload, err := b64.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("bad payload encoding")
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, errors.New("bad payload")
	}
	return claims, nil
}

func halfHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return b64.EncodeToString(sum[:len(sum)/2])
}
