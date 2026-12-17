package fcm

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"

	"github.com/LynnfiniteOrg/doppel/internal/fakes/googleauth"
)

const KeyID = "doppel0fcm0service0account0key0000001"

var serviceAccountKey = mustKey(googleauth.KeyPEM)

func mustKey(s string) *rsa.PrivateKey {
	block, _ := pem.Decode([]byte(s))
	if block == nil {
		panic("fcm: bad service account key")
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		panic("fcm: " + err.Error())
	}
	return k.(*rsa.PrivateKey)
}

func ClientEmail(project string) string { return googleauth.ClientEmail(project) }

func ServiceAccount(project, base string) map[string]string {
	return map[string]string{
		"type":                        "service_account",
		"project_id":                  project,
		"private_key_id":              KeyID,
		"private_key":                 googleauth.KeyPEM,
		"client_email":                ClientEmail(project),
		"client_id":                   "100000000000000000001",
		"auth_uri":                    base + "/o/oauth2/auth",
		"token_uri":                   base + TokenPath,
		"auth_provider_x509_cert_url": base + "/oauth2/v1/certs",
		"client_x509_cert_url":        base + "/robot/v1/metadata/x509/" + strings.ReplaceAll(ClientEmail(project), "@", "%40"),
		"universe_domain":             "googleapis.com",
	}
}

var b64 = base64.RawURLEncoding

var sendScopes = []string{"https://www.googleapis.com/auth/firebase.messaging", "https://www.googleapis.com/auth/cloud-platform"}
