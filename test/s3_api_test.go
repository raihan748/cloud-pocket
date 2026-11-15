package test

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"cloud-pocket/pkg/auth"
	"cloud-pocket/pkg/s3"
	"cloud-pocket/pkg/storage"
)

func setupTestServer(t *testing.T, authEnabled bool) (*httptest.Server, *storage.DiskEngine, *auth.Validator) {
	tempDir := t.TempDir()
	engine, err := storage.NewDiskEngine(tempDir)
	if err != nil {
		t.Fatalf("failed to create storage engine: %v", err)
	}

	var authVal *auth.Validator
	if authEnabled {
		authVal = auth.NewValidator(true, "test-access-key", "test-secret-key", "us-east-1")
	}

	handler := s3.NewHandler(engine, authVal)
	server := httptest.NewServer(handler)
	t.Cleanup(func() {
		server.Close()
	})

	return server, engine, authVal
}

// 1. TestCreateBucket
func TestCreateBucket(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	req, err := http.NewRequest(http.MethodPut, server.URL+"/test-bucket", nil)
	if err != nil {
		t.Fatalf("request error: %v", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("client error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	loc := resp.Header.Get("Location")
	if loc != "/test-bucket" {
		t.Errorf("expected Location /test-bucket, got %s", loc)
	}

	if !engine.BucketExists("test-bucket") {
		t.Error("bucket test-bucket does not exist on disk")
	}
}

// 2. TestCreateBucketDuplicate
func TestCreateBucketDuplicate(t *testing.T) {
	server, _, _ := setupTestServer(t, false)

	// First creation
	req, _ := http.NewRequest(http.MethodPut, server.URL+"/dup-bucket", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("first creation failed: %v, status: %d", err, resp.StatusCode)
	}
	_ = resp.Body.Close()

	// Duplicate creation
	req2, _ := http.NewRequest(http.MethodPut, server.URL+"/dup-bucket", nil)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("second creation request failed: %v", err)
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != http.StatusConflict {
		t.Errorf("expected 409 Conflict, got %d", resp2.StatusCode)
	}

	var errResp s3.ErrorResponse
	if err := xml.NewDecoder(resp2.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode error XML: %v", err)
	}
	if errResp.Code != "BucketAlreadyOwnedByYou" {
		t.Errorf("expected Code BucketAlreadyOwnedByYou, got %s", errResp.Code)
	}
}

// 3. TestListBucketsEmpty
func TestListBucketsEmpty(t *testing.T) {
	server, _, _ := setupTestServer(t, false)

	resp, err := http.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	var res s3.ListAllMyBucketsResult
	if err := xml.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}

	if len(res.Buckets.Buckets) != 0 {
		t.Errorf("expected 0 buckets, got %d", len(res.Buckets.Buckets))
	}
}

// 4. TestListBucketsPopulated
func TestListBucketsPopulated(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("alpha-bucket")
	_ = engine.CreateBucket("beta-bucket")
	_ = engine.CreateBucket("gamma-bucket")

	resp, err := http.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	var res s3.ListAllMyBucketsResult
	if err := xml.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}

	if len(res.Buckets.Buckets) != 3 {
		t.Fatalf("expected 3 buckets, got %d", len(res.Buckets.Buckets))
	}

	expectedNames := []string{"alpha-bucket", "beta-bucket", "gamma-bucket"}
	for i, b := range res.Buckets.Buckets {
		if b.Name != expectedNames[i] {
			t.Errorf("expected bucket %d to be %s, got %s", i, expectedNames[i], b.Name)
		}
	}
}

// 5. TestDeleteBucketSuccess
func TestDeleteBucketSuccess(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("trash-bucket")

	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/trash-bucket", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("expected 204 No Content, got %d", resp.StatusCode)
	}

	if engine.BucketExists("trash-bucket") {
		t.Error("bucket trash-bucket still exists after deletion")
	}
}

// 6. TestDeleteBucketNotFound
func TestDeleteBucketNotFound(t *testing.T) {
	server, _, _ := setupTestServer(t, false)

	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/non-existent-bucket", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 Not Found, got %d", resp.StatusCode)
	}

	var errResp s3.ErrorResponse
	if err := xml.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}
	if errResp.Code != "NoSuchBucket" {
		t.Errorf("expected Code NoSuchBucket, got %s", errResp.Code)
	}
}

// 7. TestDeleteBucketNotEmpty
func TestDeleteBucketNotEmpty(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("full-bucket")
	_, err := engine.PutObject("full-bucket", "file.txt", strings.NewReader("sample"), 6, "text/plain")
	if err != nil {
		t.Fatalf("put object failed: %v", err)
	}

	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/full-bucket", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusConflict {
		t.Errorf("expected 409 Conflict, got %d", resp.StatusCode)
	}

	var errResp s3.ErrorResponse
	if err := xml.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}
	if errResp.Code != "BucketNotEmpty" {
		t.Errorf("expected Code BucketNotEmpty, got %s", errResp.Code)
	}
}

// 8. TestPutObject
func TestPutObject(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("data-bucket")

	payload := "Hello, Cloud Pocket S3 Engine!"
	expectedMD5 := md5.Sum([]byte(payload))
	expectedETag := fmt.Sprintf("\"%s\"", hex.EncodeToString(expectedMD5[:]))

	req, _ := http.NewRequest(http.MethodPut, server.URL+"/data-bucket/greeting.txt", strings.NewReader(payload))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	etag := resp.Header.Get("ETag")
	if etag != expectedETag {
		t.Errorf("expected ETag %s, got %s", expectedETag, etag)
	}
}

// 9. TestGetObjectSuccess
func TestGetObjectSuccess(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("data-bucket")
	payload := "Super fast local S3 mock engine in Go 1.26"
	_, _ = engine.PutObject("data-bucket", "doc.txt", strings.NewReader(payload), int64(len(payload)), "text/plain")

	resp, err := http.Get(server.URL + "/data-bucket/doc.txt")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	if string(body) != payload {
		t.Errorf("expected body %q, got %q", payload, string(body))
	}

	if resp.Header.Get("Content-Type") != "text/plain" {
		t.Errorf("expected text/plain, got %s", resp.Header.Get("Content-Type"))
	}
	if resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Errorf("expected Accept-Ranges: bytes, got %s", resp.Header.Get("Accept-Ranges"))
	}
}

// 10. TestGetObjectNotFound
func TestGetObjectNotFound(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("data-bucket")

	resp, err := http.Get(server.URL + "/data-bucket/non-existent.txt")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 Not Found, got %d", resp.StatusCode)
	}

	var errResp s3.ErrorResponse
	if err := xml.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}
	if errResp.Code != "NoSuchKey" {
		t.Errorf("expected Code NoSuchKey, got %s", errResp.Code)
	}
}

// 11. TestGetObjectRange
func TestGetObjectRange(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("range-bucket")
	payload := "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	_, _ = engine.PutObject("range-bucket", "chars.txt", strings.NewReader(payload), int64(len(payload)), "text/plain")

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/range-bucket/chars.txt", nil)
	req.Header.Set("Range", "bytes=0-9")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent {
		t.Errorf("expected 206 Partial Content, got %d", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	if string(body) != "0123456789" {
		t.Errorf("expected '0123456789', got %q", string(body))
	}

	cr := resp.Header.Get("Content-Range")
	expectedCR := fmt.Sprintf("bytes 0-9/%d", len(payload))
	if cr != expectedCR {
		t.Errorf("expected Content-Range %s, got %s", expectedCR, cr)
	}
}

// 12. TestGetObjectInvalidRange
func TestGetObjectInvalidRange(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("range-bucket")
	payload := "0123456789"
	_, _ = engine.PutObject("range-bucket", "chars.txt", strings.NewReader(payload), int64(len(payload)), "text/plain")

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/range-bucket/chars.txt", nil)
	req.Header.Set("Range", "bytes=500-600")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("expected 416 Range Not Satisfiable, got %d", resp.StatusCode)
	}

	var errResp s3.ErrorResponse
	if err := xml.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}
	if errResp.Code != "InvalidRange" {
		t.Errorf("expected Code InvalidRange, got %s", errResp.Code)
	}
}

// 13. TestGetObjectETagMatch
func TestGetObjectETagMatch(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("etag-bucket")
	payload := "Cached content payload"
	meta, _ := engine.PutObject("etag-bucket", "cache.txt", strings.NewReader(payload), int64(len(payload)), "text/plain")

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/etag-bucket/cache.txt", nil)
	req.Header.Set("If-None-Match", meta.ETag)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("expected 304 Not Modified, got %d", resp.StatusCode)
	}
}

// 14. TestGetObjectETagNoneMatch
func TestGetObjectETagNoneMatch(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("etag-bucket")
	payload := "Protected content payload"
	_, _ = engine.PutObject("etag-bucket", "protect.txt", strings.NewReader(payload), int64(len(payload)), "text/plain")

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/etag-bucket/protect.txt", nil)
	req.Header.Set("If-Match", "\"invalid-etag-does-not-match\"")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPreconditionFailed {
		t.Errorf("expected 412 Precondition Failed, got %d", resp.StatusCode)
	}

	var errResp s3.ErrorResponse
	if err := xml.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}
	if errResp.Code != "PreconditionFailed" {
		t.Errorf("expected Code PreconditionFailed, got %s", errResp.Code)
	}
}

// 15. TestDeleteObjectSuccess
func TestDeleteObjectSuccess(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("del-bucket")
	_, _ = engine.PutObject("del-bucket", "to-remove.txt", strings.NewReader("bye"), 3, "text/plain")

	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/del-bucket/to-remove.txt", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		t.Errorf("expected 204 No Content, got %d", resp.StatusCode)
	}

	if engine.ObjectExists("del-bucket", "to-remove.txt") {
		t.Error("object still exists in storage after deletion")
	}
}

// 16. TestDeleteObjectNotFound
func TestDeleteObjectNotFound(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("del-bucket")

	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/del-bucket/non-existent.txt", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 Not Found, got %d", resp.StatusCode)
	}

	var errResp s3.ErrorResponse
	if err := xml.NewDecoder(resp.Body).Decode(&errResp); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}
	if errResp.Code != "NoSuchKey" {
		t.Errorf("expected Code NoSuchKey, got %s", errResp.Code)
	}
}

// 17. TestListObjectsV2Empty
func TestListObjectsV2Empty(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("empty-list-bucket")

	resp, err := http.Get(server.URL + "/empty-list-bucket")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	var result s3.ListBucketResult
	if err := xml.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}

	if result.KeyCount != 0 {
		t.Errorf("expected KeyCount 0, got %d", result.KeyCount)
	}
	if len(result.Contents) != 0 {
		t.Errorf("expected 0 contents, got %d", len(result.Contents))
	}
}

// 18. TestListObjectsV2WithPrefix
func TestListObjectsV2WithPrefix(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("prefix-bucket")
	_, _ = engine.PutObject("prefix-bucket", "photos/beach.png", strings.NewReader("beach"), 5, "image/png")
	_, _ = engine.PutObject("prefix-bucket", "photos/mountain.png", strings.NewReader("mountain"), 8, "image/png")
	_, _ = engine.PutObject("prefix-bucket", "docs/report.pdf", strings.NewReader("pdf"), 3, "application/pdf")

	resp, err := http.Get(server.URL + "/prefix-bucket?prefix=photos/")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	var result s3.ListBucketResult
	if err := xml.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}

	if result.KeyCount != 2 {
		t.Errorf("expected KeyCount 2, got %d", result.KeyCount)
	}
	for _, c := range result.Contents {
		if !strings.HasPrefix(c.Key, "photos/") {
			t.Errorf("unexpected key %s in prefix list", c.Key)
		}
	}
}

// 19. TestListObjectsV2MaxKeys
func TestListObjectsV2MaxKeys(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("page-bucket")
	for i := 1; i <= 5; i++ {
		key := fmt.Sprintf("file-%02d.txt", i)
		_, _ = engine.PutObject("page-bucket", key, strings.NewReader("data"), 4, "text/plain")
	}

	resp, err := http.Get(server.URL + "/page-bucket?max-keys=2")
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", resp.StatusCode)
	}

	var result s3.ListBucketResult
	if err := xml.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("failed to decode XML: %v", err)
	}

	if result.KeyCount != 2 {
		t.Errorf("expected KeyCount 2, got %d", result.KeyCount)
	}
	if !result.IsTruncated {
		t.Error("expected IsTruncated to be true")
	}
	if result.NextContinuationToken == "" {
		t.Error("expected non-empty NextContinuationToken")
	}
}

// 20. TestPathTraversalProtection
func TestPathTraversalProtection(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("safe-bucket")

	traversalKeys := []string{
		"../secret.txt",
		"folder/../../etc/passwd",
		"..%2F..%2Fwindows/system32/cmd.exe",
	}

	for _, key := range traversalKeys {
		// Test direct raw request URL with traversal
		u, _ := url.Parse(server.URL + "/safe-bucket/" + key)
		req, _ := http.NewRequest(http.MethodPut, u.String(), strings.NewReader("malicious"))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusNotFound {
			t.Errorf("expected 400 or 404 for traversal key %s, got %d", key, resp.StatusCode)
		}
	}
}

// 21. TestSigV4MockAuthValid
func TestSigV4MockAuthValid(t *testing.T) {
	server, engine, _ := setupTestServer(t, true)

	_ = engine.CreateBucket("auth-bucket")

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/auth-bucket", nil)
	req.Host = req.URL.Host

	// Sign request with valid SigV4 signature
	auth.SignRequest(req, "test-access-key", "test-secret-key", "us-east-1", "s3", time.Now())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 OK for valid SigV4 request, got %d", resp.StatusCode)
	}
}

// 22. TestSigV4MockAuthInvalid
func TestSigV4MockAuthInvalid(t *testing.T) {
	server, engine, _ := setupTestServer(t, true)

	_ = engine.CreateBucket("auth-bucket")

	// Case 1: Missing Authorization header
	req1, _ := http.NewRequest(http.MethodGet, server.URL+"/auth-bucket", nil)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("request 1 failed: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for missing auth, got %d", resp1.StatusCode)
	}

	// Case 2: Wrong access key
	req2, _ := http.NewRequest(http.MethodGet, server.URL+"/auth-bucket", nil)
	req2.Host = req2.URL.Host
	auth.SignRequest(req2, "wrong-access-key", "test-secret-key", "us-east-1", "s3", time.Now())
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("request 2 failed: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for wrong access key, got %d", resp2.StatusCode)
	}

	// Case 3: Wrong signature (tampered header)
	req3, _ := http.NewRequest(http.MethodGet, server.URL+"/auth-bucket", nil)
	req3.Host = req3.URL.Host
	auth.SignRequest(req3, "test-access-key", "test-secret-key", "us-east-1", "s3", time.Now())
	req3.Header.Set("Authorization", req3.Header.Get("Authorization")+"tampered")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("request 3 failed: %v", err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 Forbidden for tampered signature, got %d", resp3.StatusCode)
	}
}

// 23. TestContentTypeDetection
func TestContentTypeDetection(t *testing.T) {
	server, engine, _ := setupTestServer(t, false)

	_ = engine.CreateBucket("mime-bucket")

	// Case 1: Put JSON file without explicit Content-Type -> should detect application/json
	jsonData := `{"name": "cloud-pocket", "type": "s3-mock"}`
	req1, _ := http.NewRequest(http.MethodPut, server.URL+"/mime-bucket/config.json", bytes.NewReader([]byte(jsonData)))
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil || resp1.StatusCode != http.StatusOK {
		t.Fatalf("put config.json failed: %v, status: %d", err, resp1.StatusCode)
	}
	_ = resp1.Body.Close()

	getResp1, err := http.Get(server.URL + "/mime-bucket/config.json")
	if err != nil {
		t.Fatalf("get config.json failed: %v", err)
	}
	defer getResp1.Body.Close()
	ct1 := getResp1.Header.Get("Content-Type")
	if !strings.Contains(ct1, "json") {
		t.Errorf("expected JSON content type, got %s", ct1)
	}

	// Case 2: Put HTML file with explicit Content-Type header
	htmlData := "<html><body><h1>Cloud Pocket</h1></body></html>"
	req2, _ := http.NewRequest(http.MethodPut, server.URL+"/mime-bucket/index.html", strings.NewReader(htmlData))
	req2.Header.Set("Content-Type", "text/html; charset=utf-8")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("put index.html failed: %v, status: %d", err, resp2.StatusCode)
	}
	_ = resp2.Body.Close()

	getResp2, err := http.Get(server.URL + "/mime-bucket/index.html")
	if err != nil {
		t.Fatalf("get index.html failed: %v", err)
	}
	defer getResp2.Body.Close()
	ct2 := getResp2.Header.Get("Content-Type")
	if !strings.Contains(ct2, "text/html") {
		t.Errorf("expected text/html content type, got %s", ct2)
	}
}
