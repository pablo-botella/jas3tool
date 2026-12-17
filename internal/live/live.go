// Package live gives tests a real store to work on, when there is one at hand. Three
// variables of the environment say which:
//
//	JAS3TOOL_CREDENTIALS   a credentials file
//	JAS3TOOL_TEST_PROFILE  a profile of that file
//	JAS3TOOL_TEST_BUCKET   a bucket of that store that tests may write to
//
// Without them these tests are skipped. With them, each test works under a prefix of
// its own, made up for the occasion, and what it leaves there is deleted at the end.
package live

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"testing"
	"time"

	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/s3client"
)

// Store returns a client of the store, the bucket and the prefix to work under, which
// ends in a slash.
func Store(t testing.TB) (c *s3client.Client, bucket, prefix string) {
	t.Helper()
	path, name, bucket := os.Getenv("JAS3TOOL_CREDENTIALS"), os.Getenv("JAS3TOOL_TEST_PROFILE"), os.Getenv("JAS3TOOL_TEST_BUCKET")
	if path == "" || name == "" || bucket == "" {
		t.Skip("there is no store to test on: JAS3TOOL_CREDENTIALS, JAS3TOOL_TEST_PROFILE and JAS3TOOL_TEST_BUCKET say which")
	}
	f, err := profiles.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.Find(name)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := p.Config()
	if err != nil {
		t.Fatal(err)
	}
	if c, err = s3client.New(cfg); err != nil {
		t.Fatal(err)
	}
	prefix = fmt.Sprintf("jas3tool-test-%s-%08x/", time.Now().UTC().Format("20060102-150405"), rand.Uint32())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		if err := Empty(ctx, c, bucket, prefix); err != nil {
			t.Errorf("something was left under %s: %v", prefix, err)
		}
	})
	return c, bucket, prefix
}

// Empty deletes all there is under a prefix, and all there was, unfinished uploads
// included.
func Empty(ctx context.Context, c *s3client.Client, bucket, prefix string) error {
	if prefix == "" {
		return fmt.Errorf("no test deletes a whole bucket")
	}
	for page, err := range c.Pages(ctx, bucket, s3client.ListOptions{Prefix: prefix}) {
		if err != nil {
			return err
		}
		keys := make([]string, len(page.Objects))
		for i, o := range page.Objects {
			keys[i] = o.Key
		}
		if failed, err := c.DeleteMany(ctx, bucket, keys); err != nil || len(failed) > 0 {
			return fmt.Errorf("%d objects not deleted: %w", len(failed), err)
		}
	}
	if state, err := c.Versioning(ctx, bucket); err == nil && state != s3client.VersionsNever {
		for page, err := range c.VersionPages(ctx, bucket, s3client.ListOptions{Prefix: prefix}) {
			if err != nil {
				return err
			}
			if failed, err := c.DeleteVersions(ctx, bucket, page.Versions); err != nil || len(failed) > 0 {
				return fmt.Errorf("%d versions not deleted: %w", len(failed), err)
			}
		}
	}
	for u, err := range c.Uploads(ctx, bucket, prefix) {
		if err != nil {
			return err
		}
		if err := c.Abort(ctx, bucket, u.Key, u.ID); err != nil {
			return err
		}
	}
	return nil
}
