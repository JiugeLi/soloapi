package payment

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	solocrypto "github.com/JiugeLi/soloapi/internal/crypto"
)

const (
	defaultStripeAPIBase   = "https://api.stripe.com"
	defaultWechatAPIBase   = "https://api.mch.weixin.qq.com"
	stripeAPIVersion       = "2026-10-28.endive"
	webhookToleranceSec    = 300
	defaultProviderTimeout = 15 * time.Second
)

// ProviderAPIError captures structured upstream payment gateway failures.
type ProviderAPIError struct {
	Provider   string
	StatusCode int
	Code       string
	Type       string
	Message    string
}

func (e *ProviderAPIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s error (%d %s): %s", e.Provider, e.StatusCode, e.Code, e.Message)
	}
	return fmt.Sprintf("%s error (%d): %s", e.Provider, e.StatusCode, e.Message)
}

// IsDefinitiveClientError returns true for non-retryable 4xx provider rejections.
func (e *ProviderAPIError) IsDefinitiveClientError() bool {
	return e.StatusCode >= 400 && e.StatusCode < 500 &&
		e.StatusCode != http.StatusTooManyRequests &&
		e.StatusCode != http.StatusRequestTimeout
}

type stripeFlexibleID string

func (s *stripeFlexibleID) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = ""
		return nil
	}
	if trimmed[0] == '"' {
		var str string
		if err := json.Unmarshal(trimmed, &str); err != nil {
			return err
		}
		*s = stripeFlexibleID(str)
		return nil
	}
	var obj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return err
	}
	*s = stripeFlexibleID(obj.ID)
	return nil
}

type stripeCheckoutInput struct {
	OrderID        string
	OrderNo        string
	WorkspaceID    string
	AppID          string
	UserID         string
	PackageName    string
	Currency       string
	PriceMinor     int64
	SuccessURL     string
	CancelURL      string
	ExpiresAt      time.Time
	IdempotencyKey string
}

type stripeCheckoutSession struct {
	ID                 string            `json:"id"`
	URL                string            `json:"url"`
	Mode               string            `json:"mode"`
	Status             string            `json:"status"`
	PaymentStatus      string            `json:"payment_status"`
	PaymentIntent      stripeFlexibleID  `json:"payment_intent"`
	Subscription       stripeFlexibleID  `json:"subscription"`
	Customer           stripeFlexibleID  `json:"customer"`
	AmountTotal        int64             `json:"amount_total"`
	Currency           string            `json:"currency"`
	ClientReferenceID  string            `json:"client_reference_id"`
	Metadata           map[string]string `json:"metadata"`
	PresentmentDetails map[string]any    `json:"presentment_details,omitempty"`
}

type stripeSubscriptionCheckoutInput struct {
	SubscriptionID  string
	WorkspaceID     string
	AppID           string
	UserID          string
	PlanName        string
	ProviderPriceID string
	Interval        string
	Currency        string
	PriceMinor      int64
	SuccessURL      string
	CancelURL       string
	IdempotencyKey  string
}

type stripeRefundInput struct {
	PaymentIntentID string
	AmountMinor     int64
	Reason          string
	OrderID         string
	RefundID        string
	OperationKey    string
}

type stripeRefundResp struct {
	ID            string            `json:"id"`
	Status        string            `json:"status"`
	Amount        int64             `json:"amount"`
	Currency      string            `json:"currency"`
	PaymentIntent stripeFlexibleID  `json:"payment_intent"`
	FailureReason string            `json:"failure_reason"`
	Metadata      map[string]string `json:"metadata"`
}

func stripeAPIBase(cfg map[string]any) string {
	if raw, _ := cfg["api_base_url"].(string); strings.TrimSpace(raw) != "" {
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	return defaultStripeAPIBase
}

func wechatAPIBase(cfg map[string]any) string {
	if raw, _ := cfg["api_base_url"].(string); strings.TrimSpace(raw) != "" {
		return strings.TrimRight(strings.TrimSpace(raw), "/")
	}
	return defaultWechatAPIBase
}

func doStripeFormRequest(ctx context.Context, client *http.Client, method, endpoint, secretKey, idempotencyKey string, form url.Values, out any) error {
	var bodyReader io.Reader
	if form != nil {
		bodyReader = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+secretKey)
	req.Header.Set("Stripe-Version", stripeAPIVersion)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if strings.TrimSpace(idempotencyKey) != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errPayload struct {
			Error struct {
				Code    string `json:"code"`
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &errPayload)
		msg := strings.TrimSpace(errPayload.Error.Message)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return &ProviderAPIError{
			Provider:   "stripe",
			StatusCode: resp.StatusCode,
			Code:       errPayload.Error.Code,
			Type:       errPayload.Error.Type,
			Message:    msg,
		}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode stripe response: %w", err)
		}
	}
	return nil
}

func stripeGetAccount(ctx context.Context, client *http.Client, baseURL, secretKey string) (string, error) {
	var res struct {
		ID string `json:"id"`
	}
	if err := doStripeFormRequest(ctx, client, http.MethodGet, baseURL+"/v1/account", secretKey, "", nil, &res); err != nil {
		return "", err
	}
	if strings.TrimSpace(res.ID) == "" {
		return "", errors.New("stripe account response missing id")
	}
	return strings.TrimSpace(res.ID), nil
}

func stripeCreateCheckoutSession(ctx context.Context, client *http.Client, baseURL, secretKey string, in stripeCheckoutInput) (stripeCheckoutSession, error) {
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("success_url", in.SuccessURL)
	form.Set("cancel_url", in.CancelURL)
	form.Set("client_reference_id", in.OrderID)
	if !in.ExpiresAt.IsZero() {
		form.Set("expires_at", strconv.FormatInt(in.ExpiresAt.Unix(), 10))
	}
	form.Set("metadata[order_id]", in.OrderID)
	form.Set("metadata[order_no]", in.OrderNo)
	form.Set("metadata[workspace_id]", in.WorkspaceID)
	form.Set("metadata[app_id]", in.AppID)
	form.Set("metadata[user_id]", in.UserID)
	form.Set("payment_intent_data[metadata][order_id]", in.OrderID)
	form.Set("payment_intent_data[metadata][workspace_id]", in.WorkspaceID)
	form.Set("line_items[0][quantity]", "1")
	form.Set("line_items[0][price_data][currency]", strings.ToLower(in.Currency))
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(in.PriceMinor, 10))
	form.Set("line_items[0][price_data][product_data][name]", in.PackageName)

	var sess stripeCheckoutSession
	err := doStripeFormRequest(
		ctx,
		client,
		http.MethodPost,
		baseURL+"/v1/checkout/sessions",
		secretKey,
		"soloapi-stripe-checkout-"+in.IdempotencyKey,
		form,
		&sess,
	)
	return sess, err
}

func stripeGetCheckoutSession(ctx context.Context, client *http.Client, baseURL, secretKey, sessionID string) (stripeCheckoutSession, error) {
	var sess stripeCheckoutSession
	err := doStripeFormRequest(
		ctx,
		client,
		http.MethodGet,
		baseURL+"/v1/checkout/sessions/"+url.PathEscape(sessionID)+"?expand[]=payment_intent",
		secretKey,
		"",
		nil,
		&sess,
	)
	return sess, err
}

func stripeExpireCheckoutSession(ctx context.Context, client *http.Client, baseURL, secretKey, sessionID string) (stripeCheckoutSession, error) {
	var sess stripeCheckoutSession
	err := doStripeFormRequest(
		ctx,
		client,
		http.MethodPost,
		baseURL+"/v1/checkout/sessions/"+url.PathEscape(sessionID)+"/expire",
		secretKey,
		"",
		url.Values{},
		&sess,
	)
	return sess, err
}

func stripeCreateSubscriptionCheckoutSession(ctx context.Context, client *http.Client, baseURL, secretKey string, in stripeSubscriptionCheckoutInput) (stripeCheckoutSession, error) {
	form := url.Values{}
	form.Set("mode", "subscription")
	form.Set("success_url", in.SuccessURL)
	form.Set("cancel_url", in.CancelURL)
	form.Set("client_reference_id", in.SubscriptionID)
	form.Set("metadata[subscription_id]", in.SubscriptionID)
	form.Set("metadata[workspace_id]", in.WorkspaceID)
	form.Set("metadata[app_id]", in.AppID)
	form.Set("metadata[user_id]", in.UserID)
	form.Set("subscription_data[metadata][subscription_id]", in.SubscriptionID)
	form.Set("subscription_data[metadata][workspace_id]", in.WorkspaceID)
	form.Set("line_items[0][quantity]", "1")
	if strings.TrimSpace(in.ProviderPriceID) != "" {
		form.Set("line_items[0][price]", strings.TrimSpace(in.ProviderPriceID))
	} else {
		interval := in.Interval
		if interval != "year" {
			interval = "month"
		}
		form.Set("line_items[0][price_data][currency]", strings.ToLower(in.Currency))
		form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(in.PriceMinor, 10))
		form.Set("line_items[0][price_data][recurring][interval]", interval)
		form.Set("line_items[0][price_data][product_data][name]", in.PlanName)
	}

	var sess stripeCheckoutSession
	err := doStripeFormRequest(
		ctx,
		client,
		http.MethodPost,
		baseURL+"/v1/checkout/sessions",
		secretKey,
		"soloapi-stripe-sub-checkout-"+in.IdempotencyKey,
		form,
		&sess,
	)
	return sess, err
}

func stripeUpdateSubscriptionCancelAtPeriodEnd(ctx context.Context, client *http.Client, baseURL, secretKey, subID string, cancelAtPeriodEnd bool) error {
	form := url.Values{}
	if cancelAtPeriodEnd {
		form.Set("cancel_at_period_end", "true")
	} else {
		form.Set("cancel_at_period_end", "false")
	}
	return doStripeFormRequest(
		ctx,
		client,
		http.MethodPost,
		baseURL+"/v1/subscriptions/"+url.PathEscape(subID),
		secretKey,
		"",
		form,
		nil,
	)
}

func stripeCancelSubscriptionImmediate(ctx context.Context, client *http.Client, baseURL, secretKey, subID string) error {
	return doStripeFormRequest(
		ctx,
		client,
		http.MethodDelete,
		baseURL+"/v1/subscriptions/"+url.PathEscape(subID),
		secretKey,
		"",
		nil,
		nil,
	)
}

func stripeCreateRefund(ctx context.Context, client *http.Client, baseURL, secretKey string, in stripeRefundInput) (stripeRefundResp, error) {
	form := url.Values{}
	form.Set("payment_intent", in.PaymentIntentID)
	if in.AmountMinor > 0 {
		form.Set("amount", strconv.FormatInt(in.AmountMinor, 10))
	}
	if strings.TrimSpace(in.Reason) != "" {
		form.Set("metadata[reason]", strings.TrimSpace(in.Reason))
	}
	form.Set("metadata[order_id]", in.OrderID)
	form.Set("metadata[refund_id]", in.RefundID)
	form.Set("metadata[operation_key]", in.OperationKey)

	var resp stripeRefundResp
	err := doStripeFormRequest(
		ctx,
		client,
		http.MethodPost,
		baseURL+"/v1/refunds",
		secretKey,
		"soloapi-refund-"+in.OperationKey,
		form,
		&resp,
	)
	return resp, err
}

func stripeGetRefund(ctx context.Context, client *http.Client, baseURL, secretKey, refundID string) (stripeRefundResp, error) {
	var resp stripeRefundResp
	err := doStripeFormRequest(
		ctx,
		client,
		http.MethodGet,
		baseURL+"/v1/refunds/"+url.PathEscape(refundID),
		secretKey,
		"",
		nil,
		&resp,
	)
	return resp, err
}

type wechatConfig struct {
	APIBaseURL           string
	MchID                string
	AppID                string
	SerialNo             string
	PrivateKeyPEM        string
	APIv3Key             string
	PlatformPublicKeyID  string
	PlatformPublicKeyPEM string
}

func extractWechatConfig(cfg map[string]any) wechatConfig {
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := cfg[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	return wechatConfig{
		APIBaseURL:           wechatAPIBase(cfg),
		MchID:                str("mch_id", "wechat_pay_mch_id"),
		AppID:                str("app_id", "wechat_pay_app_id"),
		SerialNo:             str("serial_no", "wechat_pay_serial_no"),
		PrivateKeyPEM:        str("private_key_pem", "wechat_pay_private_key"),
		APIv3Key:             str("api_v3_key", "wechat_pay_api_v3_key"),
		PlatformPublicKeyID:  str("platform_public_key_id", "wechat_pay_platform_public_key_id"),
		PlatformPublicKeyPEM: str("platform_public_key_pem", "wechat_pay_platform_public_key"),
	}
}

func parseRSAPrivateKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(pemText)))
	if block == nil {
		return nil, errors.New("invalid wechat private key PEM")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("wechat private key is not RSA")
		}
		return rsaKey, nil
	}
	if rsaKey, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return rsaKey, nil
	}
	return nil, errors.New("unsupported wechat RSA private key format")
}

func parseRSAPublicKey(pemText string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(strings.TrimSpace(pemText)))
	if block == nil {
		return nil, errors.New("invalid wechat platform public key PEM")
	}
	if pub, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		rsaPub, ok := pub.(*rsa.PublicKey)
		if !ok {
			return nil, errors.New("wechat platform key is not RSA")
		}
		return rsaPub, nil
	}
	if cert, err := x509.ParseCertificate(block.Bytes); err == nil {
		rsaPub, ok := cert.PublicKey.(*rsa.PublicKey)
		if !ok {
			return nil, errors.New("wechat platform certificate key is not RSA")
		}
		return rsaPub, nil
	}
	return nil, errors.New("unsupported wechat platform public key format")
}

func signWechatV3Authorization(method, pathWithQuery, timestamp, nonce, body, mchID, serialNo, privateKeyPEM string) (string, error) {
	priv, err := parseRSAPrivateKey(privateKeyPEM)
	if err != nil {
		return "", err
	}
	msg := method + "\n" + pathWithQuery + "\n" + timestamp + "\n" + nonce + "\n" + body + "\n"
	digest := sha256.Sum256([]byte(msg))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign wechat request: %w", err)
	}
	return fmt.Sprintf(
		`WECHATPAY2-SHA256-RSA2048 mchid="%s",nonce_str="%s",timestamp="%s",serial_no="%s",signature="%s"`,
		mchID, nonce, timestamp, serialNo, base64.StdEncoding.EncodeToString(sig),
	), nil
}

// VerifyWechatSignature validates WeChat Pay v3 webhook RSA-SHA256 signatures within a 5-minute window.
func VerifyWechatSignature(serial, timestamp, nonce, signatureB64 string, rawBody []byte, platformPubKeyPEM, expectedSerial string, now time.Time) error {
	if strings.TrimSpace(platformPubKeyPEM) == "" || strings.TrimSpace(signatureB64) == "" || strings.TrimSpace(timestamp) == "" || strings.TrimSpace(nonce) == "" {
		return ErrInvalidSignature
	}
	if strings.TrimSpace(expectedSerial) != "" && strings.TrimSpace(serial) != "" && strings.TrimSpace(serial) != strings.TrimSpace(expectedSerial) {
		return ErrInvalidSignature
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return ErrInvalidSignature
	}
	if math.Abs(float64(now.Unix()-ts)) > webhookToleranceSec {
		return ErrInvalidSignature
	}

	sigBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signatureB64))
	if err != nil {
		return ErrInvalidSignature
	}
	pub, err := parseRSAPublicKey(platformPubKeyPEM)
	if err != nil {
		return ErrInvalidSignature
	}

	msg := strings.TrimSpace(timestamp) + "\n" + strings.TrimSpace(nonce) + "\n" + string(rawBody) + "\n"
	digest := sha256.Sum256([]byte(msg))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes); err != nil {
		return ErrInvalidSignature
	}
	return nil
}

// DecryptWechatResource decrypts a WeChat Pay v3 AEAD_AES_256_GCM notification payload.
func DecryptWechatResource(apiV3Key, nonce, associatedData, ciphertextB64 string) ([]byte, error) {
	keyBytes := []byte(apiV3Key)
	if len(keyBytes) != 32 {
		return nil, errors.New("wechat api_v3_key must be 32 bytes")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(strings.TrimSpace(ciphertextB64))
	if err != nil {
		return nil, fmt.Errorf("decode wechat ciphertext: %w", err)
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return nil, fmt.Errorf("wechat aes cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("wechat aes gcm: %w", err)
	}
	var aad []byte
	if associatedData != "" {
		aad = []byte(associatedData)
	}
	plain, err := gcm.Open(nil, []byte(nonce), ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("decrypt wechat resource: %w", err)
	}
	return plain, nil
}

func doWechatRequest(ctx context.Context, client *http.Client, wcfg wechatConfig, method, pathWithQuery string, payload any, out any) error {
	if wcfg.MchID == "" || wcfg.SerialNo == "" || wcfg.PrivateKeyPEM == "" {
		return errors.New("wechat mch_id, serial_no, and private_key_pem are required")
	}
	var bodyStr string
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		bodyStr = string(b)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, err := solocrypto.RandomHex(16)
	if err != nil {
		return err
	}
	authHeader, err := signWechatV3Authorization(method, pathWithQuery, ts, nonce, bodyStr, wcfg.MchID, wcfg.SerialNo, wcfg.PrivateKeyPEM)
	if err != nil {
		return err
	}

	var reader io.Reader
	if bodyStr != "" {
		reader = strings.NewReader(bodyStr)
	}
	req, err := http.NewRequestWithContext(ctx, method, wcfg.APIBaseURL+pathWithQuery, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("Accept", "application/json")
	if bodyStr != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var errPayload struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &errPayload)
		msg := strings.TrimSpace(errPayload.Message)
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return &ProviderAPIError{
			Provider:   "wechat",
			StatusCode: resp.StatusCode,
			Code:       errPayload.Code,
			Message:    msg,
		}
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode wechat response: %w", err)
		}
	}
	return nil
}

type wechatOrderStatus struct {
	AppID         string `json:"appid"`
	MchID         string `json:"mchid"`
	OutTradeNo    string `json:"out_trade_no"`
	TransactionID string `json:"transaction_id"`
	TradeState    string `json:"trade_state"`
	Amount        struct {
		Total    int64  `json:"total"`
		Currency string `json:"currency"`
	} `json:"amount"`
}

type wechatRefundResp struct {
	RefundID    string `json:"refund_id"`
	OutRefundNo string `json:"out_refund_no"`
	OutTradeNo  string `json:"out_trade_no"`
	Status      string `json:"status"`
	Amount      struct {
		Refund   int64  `json:"refund"`
		Total    int64  `json:"total"`
		Currency string `json:"currency"`
	} `json:"amount"`
}

func wechatCreateNativeOrder(ctx context.Context, client *http.Client, wcfg wechatConfig, orderNo, description, notifyURL string, amountMinor int64, currency string, expiresAt time.Time) (string, error) {
	if wcfg.AppID == "" {
		return "", errors.New("wechat app_id is required")
	}
	body := map[string]any{
		"appid":        wcfg.AppID,
		"mchid":        wcfg.MchID,
		"description":  description,
		"out_trade_no": orderNo,
		"notify_url":   notifyURL,
		"amount": map[string]any{
			"total":    amountMinor,
			"currency": strings.ToUpper(currency),
		},
	}
	if !expiresAt.IsZero() {
		body["time_expire"] = expiresAt.UTC().Format(time.RFC3339)
	}
	var out struct {
		CodeURL string `json:"code_url"`
	}
	if err := doWechatRequest(ctx, client, wcfg, http.MethodPost, "/v3/pay/transactions/native", body, &out); err != nil {
		return "", err
	}
	if strings.TrimSpace(out.CodeURL) == "" {
		return "", errors.New("wechat native response missing code_url")
	}
	return strings.TrimSpace(out.CodeURL), nil
}

func wechatQueryOrder(ctx context.Context, client *http.Client, wcfg wechatConfig, orderNo string) (wechatOrderStatus, error) {
	var out wechatOrderStatus
	path := fmt.Sprintf("/v3/pay/transactions/out-trade-no/%s?mchid=%s", url.PathEscape(orderNo), url.QueryEscape(wcfg.MchID))
	err := doWechatRequest(ctx, client, wcfg, http.MethodGet, path, nil, &out)
	return out, err
}

func wechatCloseOrder(ctx context.Context, client *http.Client, wcfg wechatConfig, orderNo string) error {
	path := fmt.Sprintf("/v3/pay/transactions/out-trade-no/%s/close", url.PathEscape(orderNo))
	return doWechatRequest(ctx, client, wcfg, http.MethodPost, path, map[string]any{"mchid": wcfg.MchID}, nil)
}

func wechatCreateRefund(ctx context.Context, client *http.Client, wcfg wechatConfig, orderNo, outRefundNo, reason, notifyURL string, refundMinor, totalMinor int64, currency string) (wechatRefundResp, error) {
	body := map[string]any{
		"out_trade_no":  orderNo,
		"out_refund_no": outRefundNo,
		"amount": map[string]any{
			"refund":   refundMinor,
			"total":    totalMinor,
			"currency": strings.ToUpper(currency),
		},
	}
	if strings.TrimSpace(reason) != "" {
		body["reason"] = strings.TrimSpace(reason)
	}
	if strings.TrimSpace(notifyURL) != "" {
		body["notify_url"] = strings.TrimSpace(notifyURL)
	}
	var out wechatRefundResp
	err := doWechatRequest(ctx, client, wcfg, http.MethodPost, "/v3/refund/domestic/refunds", body, &out)
	return out, err
}

func wechatQueryRefund(ctx context.Context, client *http.Client, wcfg wechatConfig, outRefundNo string) (wechatRefundResp, error) {
	var out wechatRefundResp
	path := fmt.Sprintf("/v3/refund/domestic/refunds/%s", url.PathEscape(outRefundNo))
	err := doWechatRequest(ctx, client, wcfg, http.MethodGet, path, nil, &out)
	return out, err
}
