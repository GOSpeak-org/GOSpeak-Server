package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/NoelOrin/objectstore"

	"GOSpeak/internal/model"
)

// ObjectStoreProvider 用 objectstore.Backend 承载对象读写；
// 预签名直传与公开 URL 属于调用方语义，仍由本层提供。
type ObjectStoreProvider struct {
	backend     objectstore.Backend
	presigner   objectstore.Presigner
	publicURLer objectstore.PublicURLer
}

var _ Provider = (*ObjectStoreProvider)(nil)

// NewProvider 按存储配置构造 provider。
func NewProvider(cfg model.StorageConfig, localDir string) (Provider, error) {
	libCfg := objectstore.Config{
		LocalDir:        localDir,
		S3Endpoint:      cfg.Endpoint,
		S3Bucket:        cfg.Bucket,
		S3Region:        cfg.Region,
		S3AccessKey:     cfg.AccessKey,
		S3SecretKey:     cfg.SecretKey,
		S3PublicBaseURL: cfg.PublicBaseURL,
		S3Timeout:       5 * time.Second,
		S3PresignTTL:    5 * time.Minute,
		// handler 已把 path_prefix 写进 object key，这里不能再设 S3Prefix。
	}
	if cfg.PublicBaseURL != "" {
		libCfg.PublicURL = cfg.PublicBaseURL
	} else {
		libCfg.PublicURL = "/uploads"
	}
	switch cfg.ProviderType {
	case "s3":
		libCfg.Driver = "s3"
	case "local", "":
		libCfg.Driver = "local"
		if libCfg.LocalDir == "" {
			libCfg.LocalDir = "./uploads"
		}
	default:
		return nil, fmt.Errorf("provider_type must be s3 or local")
	}

	backend, err := objectstore.Open(libCfg)
	if err != nil {
		return nil, err
	}
	p := &ObjectStoreProvider{backend: backend}
	if presigner, ok := backend.(objectstore.Presigner); ok {
		p.presigner = presigner
	}
	if publicURLer, ok := backend.(objectstore.PublicURLer); ok {
		p.publicURLer = publicURLer
	}
	return p, nil
}

func (p *ObjectStoreProvider) PresignUpload(key string, contentType string, size int64) (*PresignedResult, error) {
	if p.presigner == nil {
		return &PresignedResult{ObjectKey: key}, nil
	}
	up, err := p.presigner.PresignUpload(context.Background(), key, contentType, size, 0)
	if err != nil {
		return nil, err
	}
	return &PresignedResult{
		UploadURL: up.URL,
		ObjectKey: up.ObjectKey,
		PublicURL: p.GetPublicURL(up.ObjectKey),
	}, nil
}

// maxUnboundedUploadBytes 是调用方未声明大小时 UploadFromReader 的兜底上限。
// 后端接口 Put 只接受 []byte，无法真正流式上传；这里至少保证 io.ReadAll 不会
// 对无限流/异常长流无界吃内存（handler 正常路径已按 MaxFileSize 预校验）。
const maxUnboundedUploadBytes = 64 << 20 // 64 MiB

func (p *ObjectStoreProvider) UploadFromReader(key string, reader io.Reader, size int64, contentType string) (string, error) {
	limit := int64(maxUnboundedUploadBytes)
	if size > 0 {
		limit = size
	}
	// 多读 1 字节用于判断真实长度是否超出声明/上限。
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return "", fmt.Errorf("read upload failed: %w", err)
	}
	if size > 0 {
		if int64(len(data)) != size {
			return "", fmt.Errorf("upload truncated: read %d of %d bytes", len(data), size)
		}
	} else if int64(len(data)) > limit {
		return "", fmt.Errorf("upload exceeds %d bytes without declared size", limit)
	}
	if err := p.backend.Put(context.Background(), key, data, contentType); err != nil {
		return "", err
	}
	return p.GetPublicURL(key), nil
}

func (p *ObjectStoreProvider) GetPublicURL(key string) string {
	if p.publicURLer == nil {
		return key
	}
	return p.publicURLer.PublicURL(key)
}

func (p *ObjectStoreProvider) Delete(key string) error {
	return p.backend.Delete(context.Background(), key)
}

func (p *ObjectStoreProvider) TestConnection() error {
	return p.backend.TestConnection(context.Background())
}

func (p *ObjectStoreProvider) HeadObjectSize(key string) (int64, error) {
	size, _, err := p.backend.Stat(context.Background(), key)
	if errors.Is(err, objectstore.ErrNotFound) {
		return 0, fmt.Errorf("object not found: %s", key)
	}
	if err != nil {
		return 0, fmt.Errorf("stat object failed: %w", err)
	}
	return size, nil
}
