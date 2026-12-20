package s3

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Presigner wraps a single cached s3.PresignClient (never rebuilt per call).
type Presigner struct {
	client   *s3.Client
	presign  *s3.PresignClient
	bucket   string
}

func New(client *s3.Client, bucket string) *Presigner {
	return &Presigner{
		client:  client,
		presign: s3.NewPresignClient(client),
		bucket:  bucket,
	}
}

func (p *Presigner) Bucket() string { return p.bucket }

// PutObject presigns a PUT bound to a specific content type and content length
// so the signature itself constrains size/type.
func (p *Presigner) PutObject(ctx context.Context, key, contentType string, contentLength int64, ttl time.Duration) (string, int64, error) {
	input := &s3.PutObjectInput{
		Bucket: aws.String(p.bucket),
		Key:    aws.String(key),
	}
	if contentType != "" {
		input.ContentType = aws.String(contentType)
	}
	if contentLength > 0 {
		input.ContentLength = aws.Int64(contentLength)
	}
	req, err := p.presign.PresignPutObject(ctx, input, func(opts *s3.PresignOptions) {
		opts.Expires = ttl
	})
	if err != nil {
		return "", 0, fmt.Errorf("presign put object: %w", err)
	}
	return req.URL, time.Now().Add(ttl).Unix(), nil
}

func (p *Presigner) GetObject(ctx context.Context, key string, ttl time.Duration) (string, int64, error) {
	req, err := p.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(p.bucket),
		Key:    aws.String(key),
	}, func(opts *s3.PresignOptions) {
		opts.Expires = ttl
	})
	if err != nil {
		return "", 0, fmt.Errorf("presign get object: %w", err)
	}
	return req.URL, time.Now().Add(ttl).Unix(), nil
}

// HeadObject verifies an uploaded object's real size and content type.
func (p *Presigner) HeadObject(ctx context.Context, key string) (int64, string, error) {
	out, err := p.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(p.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return 0, "", fmt.Errorf("head object: %w", err)
	}
	size := int64(0)
	if out.ContentLength != nil {
		size = *out.ContentLength
	}
	ct := ""
	if out.ContentType != nil {
		ct = *out.ContentType
	}
	return size, ct, nil
}

// DeleteObject removes an object (used by GC and failed-upload cleanup).
func (p *Presigner) DeleteObject(ctx context.Context, key string) error {
	_, err := p.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(p.bucket),
		Key:    aws.String(key),
	})
	return err
}

