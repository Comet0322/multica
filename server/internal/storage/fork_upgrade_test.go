package storage

import (
	"context"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestForkUpgradeObjectStorage(t *testing.T) {
	mode := os.Getenv("MULTICA_FORK_STORAGE_TEST")
	if mode == "" {
		t.Skip("isolated MinIO test endpoint required")
	}
	store := NewS3StorageFromEnv()
	if store == nil || !store.usePathStyle {
		t.Fatal("expected path-style storage")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const key = "retained/upgrade-marker"
	switch mode {
	case "seed":
		if _, err := store.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(store.bucket)}); err != nil {
			t.Fatal("cannot provision disposable bucket", err)
		}
		if _, err := store.Upload(ctx, key, []byte("retained before upgrade"), "text/plain", "marker.txt"); err != nil {
			t.Fatal("cannot write upgrade marker", err)
		}
	case "check":
		reader, err := store.GetReader(ctx, key)
		if err != nil {
			t.Fatal("cannot read upgrade marker", err)
		}
		defer reader.Close()
		body, err := io.ReadAll(reader)
		if err != nil || string(body) != "retained before upgrade" {
			t.Fatal("upgrade marker differs", err)
		}
	default:
		t.Fatal(fmt.Sprintf("unknown test phase %q", mode))
	}
}
