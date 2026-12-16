package katabira

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// s3RunStore keeps run records in Amazon S3 or an S3-compatible service. It
// uses the AWS SDK's default credentials. The URI query may set region,
// endpoint (for an emulator or another S3-compatible service) and
// use_path_style.
type s3RunStore struct {
	loc    runStoreLocation
	client *s3.Client
}

func openS3RunStore(ctx context.Context, loc runStoreLocation) (runStore, error) {
	var loadOptions []func(*config.LoadOptions) error
	if region := loc.query.Get("region"); region != "" {
		loadOptions = append(loadOptions, config.WithRegion(region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, loadOptions...)
	if err != nil {
		return nil, err
	}
	pathStyle := false
	if raw := loc.query.Get("use_path_style"); raw != "" {
		if pathStyle, err = strconv.ParseBool(raw); err != nil {
			return nil, fmt.Errorf("use_path_style must be true or false, got %q", raw)
		}
	}
	endpoint := loc.query.Get("endpoint")
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		o.UsePathStyle = pathStyle
	})
	return &s3RunStore{loc: loc, client: client}, nil
}

func (s *s3RunStore) String() string { return s.loc.uri }

func (s *s3RunStore) put(ctx context.Context, runID, name string, data []byte) error {
	_, err := s.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(s.loc.bucket),
		Key:    aws.String(s.loc.key(runID, name)),
		Body:   bytes.NewReader(data),
	})
	return err
}

func (s *s3RunStore) get(ctx context.Context, runID, name string) ([]byte, error) {
	out, err := s.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(s.loc.bucket),
		Key:    aws.String(s.loc.key(runID, name)),
	})
	var noKey *types.NoSuchKey
	if errors.As(err, &noKey) {
		return nil, errRecordNotExist(s, runID, name)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	return io.ReadAll(out.Body)
}

func (s *s3RunStore) list(ctx context.Context, runID string) ([]string, error) {
	prefix := s.loc.key(runID, "")
	var names []string
	pages := s3.NewListObjectsV2Paginator(s.client, &s3.ListObjectsV2Input{
		Bucket: aws.String(s.loc.bucket),
		Prefix: aws.String(prefix),
	})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, object := range page.Contents {
			if name := strings.TrimPrefix(aws.ToString(object.Key), prefix); name != "" && !strings.HasSuffix(name, "/") {
				names = append(names, name)
			}
		}
	}
	return names, nil
}
