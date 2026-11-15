package storage

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrNoSuchBucket        = errors.New("NoSuchBucket")
	ErrBucketAlreadyExists = errors.New("BucketAlreadyOwnedByYou")
	ErrBucketNotEmpty      = errors.New("BucketNotEmpty")
	ErrNoSuchKey           = errors.New("NoSuchKey")
	ErrInvalidBucketName   = errors.New("InvalidBucketName")
	ErrInvalidKey          = errors.New("InvalidKey")
	ErrInvalidRange        = errors.New("InvalidRange")
	ErrPreconditionFailed  = errors.New("PreconditionFailed")
)

type BucketInfo struct {
	Name         string    `json:"name"`
	CreationDate time.Time `json:"creation_date"`
}

type ObjectMeta struct {
	Key          string    `json:"key"`
	Bucket       string    `json:"bucket"`
	Size         int64     `json:"size"`
	ETag         string    `json:"etag"`
	ContentType  string    `json:"content_type"`
	LastModified time.Time `json:"last_modified"`
}

type ByteRange struct {
	Start int64
	End   int64
}

type ListObjectsV2Result struct {
	Name                  string
	Prefix                string
	KeyCount              int
	MaxKeys               int
	IsTruncated           bool
	ContinuationToken     string
	NextContinuationToken string
	Objects               []ObjectMeta
}

type DiskEngine struct {
	rootDir string
	mu      sync.RWMutex
}

func NewDiskEngine(rootDir string) (*DiskEngine, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(absRoot, 0755); err != nil {
		return nil, err
	}
	metaDir := filepath.Join(absRoot, ".cloudpocket_meta")
	if err := os.MkdirAll(metaDir, 0755); err != nil {
		return nil, err
	}
	return &DiskEngine{
		rootDir: absRoot,
	}, nil
}

func (d *DiskEngine) RootDir() string {
	return d.rootDir
}

func (d *DiskEngine) validateBucketName(name string) error {
	if len(name) < 3 || len(name) > 63 {
		return ErrInvalidBucketName
	}
	if strings.Contains(name, "/") || strings.Contains(name, "\\") || strings.Contains(name, "..") {
		return ErrInvalidBucketName
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' {
			continue
		}
		return ErrInvalidBucketName
	}
	if name[0] == '-' || name[0] == '.' || name[len(name)-1] == '-' || name[len(name)-1] == '.' {
		return ErrInvalidBucketName
	}
	if strings.Contains(name, "..") || strings.Contains(name, ".-") || strings.Contains(name, "-.") {
		return ErrInvalidBucketName
	}
	return nil
}

func (d *DiskEngine) sanitizeKey(key string) (string, error) {
	if key == "" {
		return "", ErrInvalidKey
	}
	// Check for path traversal attempts
	clean := path.Clean("/" + key)
	clean = strings.TrimPrefix(clean, "/")
	if clean == "" || clean == "." {
		return "", ErrInvalidKey
	}
	parts := strings.Split(key, "/")
	for _, p := range parts {
		if p == ".." {
			return "", ErrInvalidKey
		}
	}
	if strings.HasPrefix(clean, "../") || clean == ".." {
		return "", ErrInvalidKey
	}
	return clean, nil
}

func (d *DiskEngine) bucketPath(bucket string) string {
	return filepath.Join(d.rootDir, bucket)
}

func (d *DiskEngine) metaBucketPath(bucket string) string {
	return filepath.Join(d.rootDir, ".cloudpocket_meta", bucket)
}

func (d *DiskEngine) objectPath(bucket, sanitizedKey string) string {
	return filepath.Join(d.bucketPath(bucket), filepath.FromSlash(sanitizedKey))
}

func (d *DiskEngine) metaObjectPath(bucket, sanitizedKey string) string {
	return filepath.Join(d.metaBucketPath(bucket), filepath.FromSlash(sanitizedKey)+".json")
}

func (d *DiskEngine) CreateBucket(name string) error {
	if err := d.validateBucketName(name); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	bPath := d.bucketPath(name)
	if info, err := os.Stat(bPath); err == nil && info.IsDir() {
		return ErrBucketAlreadyExists
	}

	if err := os.MkdirAll(bPath, 0755); err != nil {
		return err
	}
	_ = os.MkdirAll(d.metaBucketPath(name), 0755)

	bucketMetaPath := filepath.Join(d.metaBucketPath(name), "_bucket.json")
	bInfo := BucketInfo{
		Name:         name,
		CreationDate: time.Now().UTC(),
	}
	data, _ := json.Marshal(bInfo)
	_ = os.WriteFile(bucketMetaPath, data, 0644)

	return nil
}

func (d *DiskEngine) DeleteBucket(name string) error {
	if err := d.validateBucketName(name); err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	bPath := d.bucketPath(name)
	if info, err := os.Stat(bPath); err != nil || !info.IsDir() {
		return ErrNoSuchBucket
	}

	// Check if bucket has any files
	var hasFiles bool
	err := filepath.Walk(bPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path != bPath && !info.IsDir() {
			hasFiles = true
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasFiles {
		return ErrBucketNotEmpty
	}

	_ = os.RemoveAll(d.metaBucketPath(name))
	return os.RemoveAll(bPath)
}

func (d *DiskEngine) BucketExists(name string) bool {
	if err := d.validateBucketName(name); err != nil {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()

	bPath := d.bucketPath(name)
	info, err := os.Stat(bPath)
	return err == nil && info.IsDir()
}

func (d *DiskEngine) ListBuckets() ([]BucketInfo, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	entries, err := os.ReadDir(d.rootDir)
	if err != nil {
		return nil, err
	}

	var buckets []BucketInfo
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		bName := entry.Name()
		if err := d.validateBucketName(bName); err != nil {
			continue
		}

		bMetaPath := filepath.Join(d.metaBucketPath(bName), "_bucket.json")
		var bInfo BucketInfo
		if metaBytes, err := os.ReadFile(bMetaPath); err == nil {
			_ = json.Unmarshal(metaBytes, &bInfo)
		}
		if bInfo.Name == "" {
			bInfo.Name = bName
			if info, err := entry.Info(); err == nil {
				bInfo.CreationDate = info.ModTime().UTC()
			} else {
				bInfo.CreationDate = time.Now().UTC()
			}
		}
		buckets = append(buckets, bInfo)
	}

	sort.Slice(buckets, func(i, j int) bool {
		return buckets[i].Name < buckets[j].Name
	})

	return buckets, nil
}

func (d *DiskEngine) PutObject(bucket, key string, data io.Reader, size int64, contentType string) (*ObjectMeta, error) {
	if !d.BucketExists(bucket) {
		return nil, ErrNoSuchBucket
	}

	cleanKey, err := d.sanitizeKey(key)
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	objPath := d.objectPath(bucket, cleanKey)
	dirPath := filepath.Dir(objPath)
	if err := os.MkdirAll(dirPath, 0755); err != nil {
		return nil, err
	}

	tmpFile, err := os.CreateTemp(dirPath, ".upload_*")
	if err != nil {
		return nil, err
	}
	tmpName := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpName)
	}()

	hasher := md5.New()
	writer := io.MultiWriter(tmpFile, hasher)

	written, err := io.Copy(writer, data)
	if err != nil {
		return nil, err
	}

	etag := fmt.Sprintf("\"%x\"", hasher.Sum(nil))

	// Detect content type if empty or default
	if contentType == "" || contentType == "application/octet-stream" {
		if extType := mime.TypeByExtension(filepath.Ext(cleanKey)); extType != "" {
			contentType = extType
		} else {
			buf := make([]byte, 512)
			_, _ = tmpFile.Seek(0, io.SeekStart)
			n, _ := tmpFile.Read(buf)
			if n > 0 {
				contentType = http.DetectContentType(buf[:n])
			} else {
				contentType = "application/octet-stream"
			}
		}
	}

	if err := tmpFile.Close(); err != nil {
		return nil, err
	}

	// Rename temp to target file
	if err := os.Rename(tmpName, objPath); err != nil {
		// On Windows, target must be removed first if it exists
		_ = os.Remove(objPath)
		if err := os.Rename(tmpName, objPath); err != nil {
			return nil, err
		}
	}

	now := time.Now().UTC()
	meta := &ObjectMeta{
		Key:          cleanKey,
		Bucket:       bucket,
		Size:         written,
		ETag:         etag,
		ContentType:  contentType,
		LastModified: now,
	}

	// Save metadata
	metaPath := d.metaObjectPath(bucket, cleanKey)
	_ = os.MkdirAll(filepath.Dir(metaPath), 0755)
	if metaBytes, err := json.Marshal(meta); err == nil {
		_ = os.WriteFile(metaPath, metaBytes, 0644)
	}

	return meta, nil
}

func (d *DiskEngine) GetObject(bucket, key string, byteRange *ByteRange) (*ObjectMeta, io.ReadCloser, error) {
	if !d.BucketExists(bucket) {
		return nil, nil, ErrNoSuchBucket
	}

	cleanKey, err := d.sanitizeKey(key)
	if err != nil {
		return nil, nil, err
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	objPath := d.objectPath(bucket, cleanKey)
	fi, err := os.Stat(objPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, ErrNoSuchKey
		}
		return nil, nil, err
	}
	if fi.IsDir() {
		return nil, nil, ErrNoSuchKey
	}

	meta := d.loadObjectMeta(bucket, cleanKey, fi)

	file, err := os.Open(objPath)
	if err != nil {
		return nil, nil, err
	}

	if byteRange != nil {
		if byteRange.Start < 0 || byteRange.Start >= fi.Size() || byteRange.End < byteRange.Start || byteRange.End >= fi.Size() {
			_ = file.Close()
			return nil, nil, ErrInvalidRange
		}
		if _, err := file.Seek(byteRange.Start, io.SeekStart); err != nil {
			_ = file.Close()
			return nil, nil, err
		}
		length := byteRange.End - byteRange.Start + 1
		limited := struct {
			io.Reader
			io.Closer
		}{
			Reader: io.LimitReader(file, length),
			Closer: file,
		}
		return meta, limited, nil
	}

	return meta, file, nil
}

func (d *DiskEngine) DeleteObject(bucket, key string) error {
	if !d.BucketExists(bucket) {
		return ErrNoSuchBucket
	}

	cleanKey, err := d.sanitizeKey(key)
	if err != nil {
		return err
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	objPath := d.objectPath(bucket, cleanKey)
	fi, err := os.Stat(objPath)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrNoSuchKey
		}
		return err
	}
	if fi.IsDir() {
		return ErrNoSuchKey
	}

	if err := os.Remove(objPath); err != nil {
		return err
	}

	metaPath := d.metaObjectPath(bucket, cleanKey)
	_ = os.Remove(metaPath)

	// Clean up empty parent directories
	d.cleanEmptyDirs(filepath.Dir(objPath), d.bucketPath(bucket))
	d.cleanEmptyDirs(filepath.Dir(metaPath), d.metaBucketPath(bucket))

	return nil
}

func (d *DiskEngine) cleanEmptyDirs(dir, stopDir string) {
	for dir != stopDir && strings.HasPrefix(dir, stopDir) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			break
		}
		parent := filepath.Dir(dir)
		_ = os.Remove(dir)
		dir = parent
	}
}

func (d *DiskEngine) ObjectExists(bucket, key string) bool {
	if !d.BucketExists(bucket) {
		return false
	}
	cleanKey, err := d.sanitizeKey(key)
	if err != nil {
		return false
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	objPath := d.objectPath(bucket, cleanKey)
	fi, err := os.Stat(objPath)
	return err == nil && !fi.IsDir()
}

func (d *DiskEngine) loadObjectMeta(bucket, key string, fi os.FileInfo) *ObjectMeta {
	metaPath := d.metaObjectPath(bucket, key)
	if metaBytes, err := os.ReadFile(metaPath); err == nil {
		var meta ObjectMeta
		if err := json.Unmarshal(metaBytes, &meta); err == nil && meta.ETag != "" {
			return &meta
		}
	}

	// Fallback calculation if metadata file is absent
	objPath := d.objectPath(bucket, key)
	hasher := md5.New()
	f, err := os.Open(objPath)
	if err == nil {
		_, _ = io.Copy(hasher, f)
		_ = f.Close()
	}
	etag := fmt.Sprintf("\"%x\"", hasher.Sum(nil))

	ct := mime.TypeByExtension(filepath.Ext(key))
	if ct == "" {
		ct = "application/octet-stream"
	}

	return &ObjectMeta{
		Key:          key,
		Bucket:       bucket,
		Size:         fi.Size(),
		ETag:         etag,
		ContentType:  ct,
		LastModified: fi.ModTime().UTC(),
	}
}

func (d *DiskEngine) ListObjectsV2(bucket, prefix, continuationToken string, maxKeys int) (*ListObjectsV2Result, error) {
	if !d.BucketExists(bucket) {
		return nil, ErrNoSuchBucket
	}

	if maxKeys <= 0 {
		maxKeys = 1000
	}
	if maxKeys > 1000 {
		maxKeys = 1000
	}

	d.mu.RLock()
	defer d.mu.RUnlock()

	bPath := d.bucketPath(bucket)
	var allObjects []ObjectMeta

	err := filepath.Walk(bPath, func(filePath string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(bPath, filePath)
		if err != nil {
			return nil
		}
		key := filepath.ToSlash(rel)
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			return nil
		}

		meta := d.loadObjectMeta(bucket, key, info)
		allObjects = append(allObjects, *meta)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(allObjects, func(i, j int) bool {
		return allObjects[i].Key < allObjects[j].Key
	})

	startIndex := 0
	if continuationToken != "" {
		for i, obj := range allObjects {
			if obj.Key > continuationToken {
				startIndex = i
				break
			}
			if i == len(allObjects)-1 {
				startIndex = len(allObjects)
			}
		}
	}

	remaining := allObjects[startIndex:]
	isTruncated := false
	nextToken := ""

	var resultObjects []ObjectMeta
	if len(remaining) > maxKeys {
		isTruncated = true
		resultObjects = remaining[:maxKeys]
		nextToken = resultObjects[len(resultObjects)-1].Key
	} else {
		resultObjects = remaining
	}

	return &ListObjectsV2Result{
		Name:                  bucket,
		Prefix:                prefix,
		KeyCount:              len(resultObjects),
		MaxKeys:               maxKeys,
		IsTruncated:           isTruncated,
		ContinuationToken:     continuationToken,
		NextContinuationToken: nextToken,
		Objects:               resultObjects,
	}, nil
}
