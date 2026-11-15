package s3

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"cloud-pocket/pkg/auth"
	"cloud-pocket/pkg/storage"
)

type Handler struct {
	storage *storage.DiskEngine
	auth    *auth.Validator
}

func NewHandler(engine *storage.DiskEngine, authValidator *auth.Validator) *Handler {
	return &Handler{
		storage: engine,
		auth:    authValidator,
	}
}

func (h *Handler) generateRequestID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

func (h *Handler) writeXMLError(w http.ResponseWriter, r *http.Request, code, message string, status int) {
	reqID := h.generateRequestID()
	errResp := ErrorResponse{
		Code:      code,
		Message:   message,
		Resource:  r.URL.Path,
		RequestId: reqID,
	}

	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("x-amz-request-id", reqID)
	w.WriteHeader(status)

	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(errResp)
}

func (h *Handler) writeStorageError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrNoSuchBucket):
		h.writeXMLError(w, r, "NoSuchBucket", "The specified bucket does not exist.", http.StatusNotFound)
	case errors.Is(err, storage.ErrBucketAlreadyExists):
		h.writeXMLError(w, r, "BucketAlreadyOwnedByYou", "Your previous request to create the named bucket succeeded and you already own it.", http.StatusConflict)
	case errors.Is(err, storage.ErrBucketNotEmpty):
		h.writeXMLError(w, r, "BucketNotEmpty", "The bucket you tried to delete is not empty.", http.StatusConflict)
	case errors.Is(err, storage.ErrNoSuchKey):
		h.writeXMLError(w, r, "NoSuchKey", "The specified key does not exist.", http.StatusNotFound)
	case errors.Is(err, storage.ErrInvalidBucketName):
		h.writeXMLError(w, r, "InvalidBucketName", "The specified bucket is not valid.", http.StatusBadRequest)
	case errors.Is(err, storage.ErrInvalidKey):
		h.writeXMLError(w, r, "InvalidArgument", "The specified key is not valid or contains prohibited path traversal sequences.", http.StatusBadRequest)
	case errors.Is(err, storage.ErrInvalidRange):
		h.writeXMLError(w, r, "InvalidRange", "The requested range cannot be satisfied.", http.StatusRequestedRangeNotSatisfiable)
	case errors.Is(err, storage.ErrPreconditionFailed):
		h.writeXMLError(w, r, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold.", http.StatusPreconditionFailed)
	default:
		h.writeXMLError(w, r, "InternalError", err.Error(), http.StatusInternalServerError)
	}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Reject path traversal attacks early
	rawPath := r.URL.EscapedPath()
	if unescaped, err := url.PathUnescape(rawPath); err == nil {
		if strings.Contains(unescaped, "..") {
			h.writeXMLError(w, r, "InvalidArgument", "Invalid path sequence containing directory traversal", http.StatusBadRequest)
			return
		}
	} else if strings.Contains(rawPath, "..") {
		h.writeXMLError(w, r, "InvalidArgument", "Invalid path sequence containing directory traversal", http.StatusBadRequest)
		return
	}

	// Validate Auth if enabled
	if h.auth != nil && h.auth.Enabled {
		if err := h.auth.Validate(r); err != nil {
			switch {
			case errors.Is(err, auth.ErrMissingAuthHeader):
				h.writeXMLError(w, r, "MissingSecurityHeader", "Your request was missing a required header: Authorization", http.StatusForbidden)
			case errors.Is(err, auth.ErrInvalidAccessKeyId):
				h.writeXMLError(w, r, "InvalidAccessKeyId", "The AWS Access Key Id you provided does not exist in our records.", http.StatusForbidden)
			case errors.Is(err, auth.ErrSignatureDoesNotMatch):
				h.writeXMLError(w, r, "SignatureDoesNotMatch", "The request signature we calculated does not match the signature you provided.", http.StatusForbidden)
			default:
				h.writeXMLError(w, r, "AccessDenied", "Access Denied: "+err.Error(), http.StatusForbidden)
			}
			return
		}
	}

	// Parse S3 path: /{bucket}/{key...}
	cleanPath := strings.TrimPrefix(r.URL.Path, "/")
	cleanPath = strings.TrimSuffix(cleanPath, "/")

	if cleanPath == "" {
		// Root operations
		switch r.Method {
		case http.MethodGet:
			h.handleListBuckets(w, r)
		default:
			h.writeXMLError(w, r, "MethodNotAllowed", "The specified method is not allowed against this resource.", http.StatusMethodNotAllowed)
		}
		return
	}

	parts := strings.SplitN(cleanPath, "/", 2)
	bucket := parts[0]

	if len(parts) == 1 {
		// Bucket level operations
		switch r.Method {
		case http.MethodPut:
			h.handleCreateBucket(w, r, bucket)
		case http.MethodGet:
			h.handleListObjectsV2(w, r, bucket)
		case http.MethodDelete:
			h.handleDeleteBucket(w, r, bucket)
		case http.MethodHead:
			h.handleHeadBucket(w, r, bucket)
		default:
			h.writeXMLError(w, r, "MethodNotAllowed", "The specified method is not allowed against this resource.", http.StatusMethodNotAllowed)
		}
		return
	}

	// Object level operations
	key := parts[1]
	switch r.Method {
	case http.MethodPut:
		h.handlePutObject(w, r, bucket, key)
	case http.MethodGet:
		h.handleGetObject(w, r, bucket, key)
	case http.MethodHead:
		h.handleHeadObject(w, r, bucket, key)
	case http.MethodDelete:
		h.handleDeleteObject(w, r, bucket, key)
	default:
		h.writeXMLError(w, r, "MethodNotAllowed", "The specified method is not allowed against this resource.", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) handleListBuckets(w http.ResponseWriter, r *http.Request) {
	buckets, err := h.storage.ListBuckets()
	if err != nil {
		h.writeStorageError(w, r, err)
		return
	}

	xmlBuckets := make([]XMLBucket, 0, len(buckets))
	for _, b := range buckets {
		xmlBuckets = append(xmlBuckets, XMLBucket{
			Name:         b.Name,
			CreationDate: FormatTimeISO8601(b.CreationDate),
		})
	}

	res := ListAllMyBucketsResult{
		Xmlns: S3XMLNamespace,
		Owner: Owner{
			ID:          "cloud-pocket",
			DisplayName: "cloud-pocket",
		},
		Buckets: BucketsContainer{
			Buckets: xmlBuckets,
		},
	}

	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(res)
}

func (h *Handler) handleCreateBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if err := h.storage.CreateBucket(bucket); err != nil {
		h.writeStorageError(w, r, err)
		return
	}

	w.Header().Set("Location", "/"+bucket)
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) handleDeleteBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if err := h.storage.DeleteBucket(bucket); err != nil {
		h.writeStorageError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) handleHeadBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	if !h.storage.BucketExists(bucket) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) handleListObjectsV2(w http.ResponseWriter, r *http.Request, bucket string) {
	q := r.URL.Query()
	prefix := q.Get("prefix")
	continuationToken := q.Get("continuation-token")
	maxKeys := 1000
	if maxKeysStr := q.Get("max-keys"); maxKeysStr != "" {
		if val, err := strconv.Atoi(maxKeysStr); err == nil && val > 0 {
			maxKeys = val
		}
	}

	result, err := h.storage.ListObjectsV2(bucket, prefix, continuationToken, maxKeys)
	if err != nil {
		h.writeStorageError(w, r, err)
		return
	}

	contents := make([]ObjectContent, 0, len(result.Objects))
	for _, obj := range result.Objects {
		contents = append(contents, ObjectContent{
			Key:          obj.Key,
			LastModified: FormatTimeISO8601(obj.LastModified),
			ETag:         obj.ETag,
			Size:         obj.Size,
			StorageClass: "STANDARD",
		})
	}

	xmlRes := ListBucketResult{
		Xmlns:                 S3XMLNamespace,
		Name:                  result.Name,
		Prefix:                result.Prefix,
		KeyCount:              result.KeyCount,
		MaxKeys:               result.MaxKeys,
		IsTruncated:           result.IsTruncated,
		ContinuationToken:     result.ContinuationToken,
		NextContinuationToken: result.NextContinuationToken,
		Contents:              contents,
	}

	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(xmlRes)
}

func (h *Handler) handlePutObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	contentType := r.Header.Get("Content-Type")
	size := r.ContentLength

	meta, err := h.storage.PutObject(bucket, key, r.Body, size, contentType)
	if err != nil {
		h.writeStorageError(w, r, err)
		return
	}

	w.Header().Set("ETag", meta.ETag)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

func parseRangeHeader(rangeHeader string, totalSize int64) (*storage.ByteRange, error) {
	if !strings.HasPrefix(rangeHeader, "bytes=") {
		return nil, storage.ErrInvalidRange
	}
	spec := strings.TrimPrefix(rangeHeader, "bytes=")
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return nil, storage.ErrInvalidRange
	}

	startStr := strings.TrimSpace(parts[0])
	endStr := strings.TrimSpace(parts[1])

	if startStr == "" && endStr == "" {
		return nil, storage.ErrInvalidRange
	}

	if startStr == "" {
		// Suffix range: -suffix
		suffix, err := strconv.ParseInt(endStr, 10, 64)
		if err != nil || suffix <= 0 {
			return nil, storage.ErrInvalidRange
		}
		if suffix > totalSize {
			suffix = totalSize
		}
		start := totalSize - suffix
		return &storage.ByteRange{Start: start, End: totalSize - 1}, nil
	}

	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil || start < 0 || start >= totalSize {
		return nil, storage.ErrInvalidRange
	}

	if endStr == "" {
		// Range: start-
		return &storage.ByteRange{Start: start, End: totalSize - 1}, nil
	}

	end, err := strconv.ParseInt(endStr, 10, 64)
	if err != nil || end < start {
		return nil, storage.ErrInvalidRange
	}
	if end >= totalSize {
		end = totalSize - 1
	}

	return &storage.ByteRange{Start: start, End: end}, nil
}

func cleanETag(etag string) string {
	return strings.Trim(strings.TrimSpace(etag), "\"")
}

func (h *Handler) handleGetObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	var byteRange *storage.ByteRange
	rangeHeader := r.Header.Get("Range")

	meta, reader, err := h.storage.GetObject(bucket, key, nil)
	if err != nil {
		h.writeStorageError(w, r, err)
		return
	}
	_ = reader.Close()

	// Check conditional headers
	if ifNoneMatch := r.Header.Get("If-None-Match"); ifNoneMatch != "" {
		if cleanETag(ifNoneMatch) == cleanETag(meta.ETag) || ifNoneMatch == "*" {
			w.Header().Set("ETag", meta.ETag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	if ifMatch := r.Header.Get("If-Match"); ifMatch != "" {
		if cleanETag(ifMatch) != cleanETag(meta.ETag) && ifMatch != "*" {
			h.writeXMLError(w, r, "PreconditionFailed", "At least one of the pre-conditions you specified did not hold.", http.StatusPreconditionFailed)
			return
		}
	}

	isRangeRequest := false
	if rangeHeader != "" {
		parsedRange, err := parseRangeHeader(rangeHeader, meta.Size)
		if err != nil {
			h.writeXMLError(w, r, "InvalidRange", "The requested range cannot be satisfied.", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		byteRange = parsedRange
		isRangeRequest = true
	}

	// Fetch reader with range if applicable
	meta, reader, err = h.storage.GetObject(bucket, key, byteRange)
	if err != nil {
		h.writeStorageError(w, r, err)
		return
	}
	defer reader.Close()

	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("ETag", meta.ETag)
	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Last-Modified", meta.LastModified.Format(http.TimeFormat))

	if isRangeRequest && byteRange != nil {
		contentLength := byteRange.End - byteRange.Start + 1
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", byteRange.Start, byteRange.End, meta.Size))
		w.Header().Set("Content-Length", strconv.FormatInt(contentLength, 10))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
		w.WriteHeader(http.StatusOK)
	}

	_, _ = io.Copy(w, reader)
}

func (h *Handler) handleHeadObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	meta, reader, err := h.storage.GetObject(bucket, key, nil)
	if err != nil {
		h.writeStorageError(w, r, err)
		return
	}
	_ = reader.Close()

	// Check conditional headers
	if ifNoneMatch := r.Header.Get("If-None-Match"); ifNoneMatch != "" {
		if cleanETag(ifNoneMatch) == cleanETag(meta.ETag) || ifNoneMatch == "*" {
			w.Header().Set("ETag", meta.ETag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	if ifMatch := r.Header.Get("If-Match"); ifMatch != "" {
		if cleanETag(ifMatch) != cleanETag(meta.ETag) && ifMatch != "*" {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
	}

	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("ETag", meta.ETag)
	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	w.Header().Set("Last-Modified", meta.LastModified.Format(http.TimeFormat))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) handleDeleteObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := h.storage.DeleteObject(bucket, key); err != nil {
		h.writeStorageError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}
