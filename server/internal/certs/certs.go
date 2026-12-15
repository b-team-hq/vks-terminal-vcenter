// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Package certs gives the server its TLS certificate. vCenter pins it when the plugin is
// registered, so it must outlive restarts: the server makes it once and keeps it in a Secret in
// its own vSphere Namespace. It publishes the certificate (not the key) in a ConfigMap, where the
// install script reads it through the Supervisor's API to register the plugin.
package certs

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"time"

	"github.com/b-team-hq/vks-terminal-vcenter/server/internal/kube"
)

const (
	// SecretName holds the certificate and its key.
	SecretName = "vks-terminal-vcenter-tls"
	// ConfigMapName publishes the certificate.
	ConfigMapName = "vks-terminal-vcenter-certificate"
)

// Labels mark the Secret and the ConfigMap as VKS Terminal's, as the service's other objects are,
// so that the installer finds them all.
var Labels = map[string]string{"app.kubernetes.io/part-of": "vks-terminal-vcenter"}

// Load returns the server's certificate, making and keeping it the first time.
func Load(ctx context.Context, k *kube.Client, namespace string) (tls.Certificate, error) {
	ns := url.PathEscape(namespace)
	secretPath := "/api/v1/namespaces/" + ns + "/secrets/" + SecretName
	var secret struct {
		Data map[string]string `json:"data"`
	}
	err := k.Do(ctx, "GET", secretPath, nil, &secret)
	if kube.IsNotFound(err) {
		certPEM, keyPEM, gerr := generate()
		if gerr != nil {
			return tls.Certificate{}, gerr
		}
		err = k.Do(ctx, "POST", "/api/v1/namespaces/"+ns+"/secrets", map[string]any{
			"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/tls",
			"metadata": map[string]any{"name": SecretName, "labels": Labels},
			"data": map[string]string{
				"tls.crt": base64.StdEncoding.EncodeToString(certPEM),
				"tls.key": base64.StdEncoding.EncodeToString(keyPEM),
			},
		}, nil)
		if err != nil && !kube.IsConflict(err) {
			return tls.Certificate{}, fmt.Errorf("keeping the TLS certificate in Secret %s: %w", SecretName, err)
		}
		// Read it back: another replica may have won the race.
		err = k.Do(ctx, "GET", secretPath, nil, &secret)
	}
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("reading Secret %s: %w", SecretName, err)
	}
	certPEM, err1 := base64.StdEncoding.DecodeString(secret.Data["tls.crt"])
	keyPEM, err2 := base64.StdEncoding.DecodeString(secret.Data["tls.key"])
	if err1 != nil || err2 != nil {
		return tls.Certificate{}, fmt.Errorf("Secret %s is not a TLS Secret", SecretName)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("Secret %s: %w", SecretName, err)
	}
	if err := publish(ctx, k, ns, string(certPEM)); err != nil {
		return tls.Certificate{}, err
	}
	return cert, nil
}

func publish(ctx context.Context, k *kube.Client, ns, certPEM string) error {
	path := "/api/v1/namespaces/" + ns + "/configmaps"
	cm := map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": ConfigMapName, "labels": Labels},
		"data":     map[string]string{"tls.crt": certPEM},
	}
	var have struct {
		Data map[string]string `json:"data"`
	}
	err := k.Do(ctx, "GET", path+"/"+ConfigMapName, nil, &have)
	switch {
	case kube.IsNotFound(err):
		err = k.Do(ctx, "POST", path, cm, nil)
	case err == nil && have.Data["tls.crt"] != certPEM:
		err = k.Do(ctx, "PUT", path+"/"+ConfigMapName, cm, nil)
	}
	if err != nil {
		return fmt.Errorf("publishing the certificate in ConfigMap %s: %w", ConfigMapName, err)
	}
	return nil
}

// generate makes a self-signed certificate. vCenter compares it with the one it pinned, so its
// names do not matter; it is valid for ten years, so that it never needs renewing in place.
func generate() (certPEM, keyPEM []byte, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "vks-terminal-vcenter", Organization: []string{"VKS Terminal for vCenter"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"vks-terminal-vcenter"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}
