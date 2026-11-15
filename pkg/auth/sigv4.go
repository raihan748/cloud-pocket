package auth

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

var (
	ErrMissingAuthHeader     = errors.New("MissingSecurityHeader")
	ErrInvalidAuthHeader     = errors.New("InvalidArgument")
	ErrInvalidAccessKeyId    = errors.New("InvalidAccessKeyId")
	ErrSignatureDoesNotMatch = errors.New("SignatureDoesNotMatch")
)

const (
	SigV4Algorithm = "AWS4-HMAC-SHA256"
	ISO8601Basic   = "20060102T150405Z"
	DateOnlyFormat = "20060102"
)

type Validator struct {
	Enabled   bool
	AccessKey string
	SecretKey string
	Region    string
}

func NewValidator(enabled bool, accessKey, secretKey, region string) *Validator {
	if region == "" {
		region = "us-east-1"
	}
	return &Validator{
		Enabled:   enabled,
		AccessKey: accessKey,
		SecretKey: secretKey,
		Region:    region,
	}
}

func (v *Validator) Validate(r *http.Request) error {
	if !v.Enabled {
		return nil
	}

	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return ErrMissingAuthHeader
	}

	if !strings.HasPrefix(authHeader, SigV4Algorithm+" ") {
		return ErrInvalidAuthHeader
	}

	headerPayload := strings.TrimPrefix(authHeader, SigV4Algorithm+" ")
	parts := strings.Split(headerPayload, ",")
	authMap := make(map[string]string)
	for _, part := range parts {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 {
			authMap[kv[0]] = kv[1]
		}
	}

	credStr, ok := authMap["Credential"]
	if !ok {
		return ErrInvalidAuthHeader
	}
	signedHeadersStr, ok := authMap["SignedHeaders"]
	if !ok {
		return ErrInvalidAuthHeader
	}
	providedSignature, ok := authMap["Signature"]
	if !ok {
		return ErrInvalidAuthHeader
	}

	credParts := strings.Split(credStr, "/")
	if len(credParts) < 5 {
		return ErrInvalidAuthHeader
	}

	accessKey := credParts[0]
	dateStamp := credParts[1]
	region := credParts[2]
	service := credParts[3]

	if accessKey != v.AccessKey {
		return ErrInvalidAccessKeyId
	}

	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		amzDate = r.Header.Get("Date")
	}
	if amzDate == "" {
		return ErrInvalidAuthHeader
	}

	// Payload hash
	payloadHash := r.Header.Get("x-amz-content-sha256")
	if payloadHash == "" {
		if r.Body != nil {
			bodyBytes, err := io.ReadAll(r.Body)
			if err != nil {
				return err
			}
			r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			h := sha256.Sum256(bodyBytes)
			payloadHash = hex.EncodeToString(h[:])
		} else {
			h := sha256.Sum256([]byte{})
			payloadHash = hex.EncodeToString(h[:])
		}
	}

	canonicalRequest := buildCanonicalRequest(r, signedHeadersStr, payloadHash)
	credScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	h := sha256.Sum256([]byte(canonicalRequest))
	canonicalRequestHash := hex.EncodeToString(h[:])

	stringToSign := fmt.Sprintf("%s\n%s\n%s\n%s",
		SigV4Algorithm,
		amzDate,
		credScope,
		canonicalRequestHash,
	)

	signingKey := getSignatureKey(v.SecretKey, dateStamp, region, service)
	expectedSignature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	if !hmac.Equal([]byte(expectedSignature), []byte(providedSignature)) {
		return ErrSignatureDoesNotMatch
	}

	return nil
}

func hmacSHA256(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

func getSignatureKey(key, dateStamp, regionName, serviceName string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+key), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(regionName))
	kService := hmacSHA256(kRegion, []byte(serviceName))
	kSigning := hmacSHA256(kService, []byte("aws4_request"))
	return kSigning
}

func buildCanonicalRequest(r *http.Request, signedHeadersStr, payloadHash string) string {
	method := r.Method

	canonicalURI := r.URL.Path
	if canonicalURI == "" {
		canonicalURI = "/"
	}
	if !strings.HasPrefix(canonicalURI, "/") {
		canonicalURI = "/" + canonicalURI
	}
	// Normalize URI
	canonicalURI = escapePath(canonicalURI)

	// Canonical Query String
	query := r.URL.Query()
	keys := make([]string, 0, len(query))
	for k := range query {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var queryParts []string
	for _, k := range keys {
		values := query[k]
		sort.Strings(values)
		for _, v := range values {
			queryParts = append(queryParts, url.QueryEscape(k)+"="+url.QueryEscape(v))
		}
	}
	canonicalQuery := strings.Join(queryParts, "&")

	// Canonical Headers
	signedHeadersList := strings.Split(signedHeadersStr, ";")
	var canonicalHeaders strings.Builder
	for _, h := range signedHeadersList {
		hLower := strings.ToLower(strings.TrimSpace(h))
		val := r.Header.Get(hLower)
		if hLower == "host" && val == "" {
			val = r.Host
		}
		canonicalHeaders.WriteString(hLower)
		canonicalHeaders.WriteString(":")
		canonicalHeaders.WriteString(strings.TrimSpace(val))
		canonicalHeaders.WriteString("\n")
	}

	return fmt.Sprintf("%s\n%s\n%s\n%s\n%s\n%s",
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		strings.ToLower(signedHeadersStr),
		payloadHash,
	)
}

func escapePath(path string) string {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

// SignRequest signs an http.Request with AWS4-HMAC-SHA256
func SignRequest(r *http.Request, accessKey, secretKey, region, service string, t time.Time) {
	if region == "" {
		region = "us-east-1"
	}
	if service == "" {
		service = "s3"
	}
	dateStamp := t.UTC().Format(DateOnlyFormat)
	amzDate := t.UTC().Format(ISO8601Basic)

	r.Header.Set("X-Amz-Date", amzDate)
	if r.Header.Get("Host") == "" && r.Host != "" {
		r.Header.Set("Host", r.Host)
	}

	payloadHash := r.Header.Get("x-amz-content-sha256")
	if payloadHash == "" {
		if r.Body != nil {
			bodyBytes, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			h := sha256.Sum256(bodyBytes)
			payloadHash = hex.EncodeToString(h[:])
		} else {
			h := sha256.Sum256([]byte{})
			payloadHash = hex.EncodeToString(h[:])
		}
		r.Header.Set("x-amz-content-sha256", payloadHash)
	}

	// Determine signed headers
	headersToSign := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	sort.Strings(headersToSign)
	signedHeadersStr := strings.Join(headersToSign, ";")

	canonicalRequest := buildCanonicalRequest(r, signedHeadersStr, payloadHash)
	credScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	h := sha256.Sum256([]byte(canonicalRequest))
	canonicalRequestHash := hex.EncodeToString(h[:])

	stringToSign := fmt.Sprintf("%s\n%s\n%s\n%s",
		SigV4Algorithm,
		amzDate,
		credScope,
		canonicalRequestHash,
	)

	signingKey := getSignatureKey(secretKey, dateStamp, region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	authHeader := fmt.Sprintf("%s Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		SigV4Algorithm,
		accessKey,
		credScope,
		signedHeadersStr,
		signature,
	)
	r.Header.Set("Authorization", authHeader)
}
