package storage

import (
	"strings"
	"testing"
)

func TestStorageEngineBasic(t *testing.T) {
	tempDir := t.TempDir()
	engine, err := NewDiskEngine(tempDir)
	if err != nil {
		t.Fatalf("failed to init engine: %v", err)
	}

	// Bucket validation
	if err := engine.CreateBucket("ab"); err != ErrInvalidBucketName {
		t.Errorf("expected ErrInvalidBucketName for short name, got %v", err)
	}
	if err := engine.CreateBucket("valid-bucket-1"); err != nil {
		t.Fatalf("create bucket failed: %v", err)
	}

	// Duplicate bucket
	if err := engine.CreateBucket("valid-bucket-1"); err != ErrBucketAlreadyExists {
		t.Errorf("expected ErrBucketAlreadyExists, got %v", err)
	}

	// Key sanitization
	if _, err := engine.sanitizeKey("../escape"); err != ErrInvalidKey {
		t.Errorf("expected ErrInvalidKey for traversal, got %v", err)
	}
	if _, err := engine.sanitizeKey(""); err != ErrInvalidKey {
		t.Errorf("expected ErrInvalidKey for empty key, got %v", err)
	}

	// Put and Get
	data := "storage engine unit test payload"
	meta, err := engine.PutObject("valid-bucket-1", "folder/sub/data.txt", strings.NewReader(data), int64(len(data)), "text/plain")
	if err != nil {
		t.Fatalf("put object failed: %v", err)
	}
	if meta.Size != int64(len(data)) {
		t.Errorf("expected size %d, got %d", len(data), meta.Size)
	}

	if !engine.ObjectExists("valid-bucket-1", "folder/sub/data.txt") {
		t.Error("expected object to exist")
	}

	// Delete bucket not empty
	if err := engine.DeleteBucket("valid-bucket-1"); err != ErrBucketNotEmpty {
		t.Errorf("expected ErrBucketNotEmpty, got %v", err)
	}

	// Delete object
	if err := engine.DeleteObject("valid-bucket-1", "folder/sub/data.txt"); err != nil {
		t.Fatalf("delete object failed: %v", err)
	}

	// Now delete empty bucket
	if err := engine.DeleteBucket("valid-bucket-1"); err != nil {
		t.Fatalf("delete bucket failed: %v", err)
	}
}
