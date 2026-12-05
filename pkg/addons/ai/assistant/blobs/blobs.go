/*
Copyright 2026 The Railgrid Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package blobs keeps the bytes of the files people attach to a
// conversation with an assistant. The receipt of each is a row in the
// assistant store, pointing here by key (assistant.Attachment.BlobRef);
// nothing else of an add-on's conversations lives outside kcp and Postgres.
//
// The seam is the code add-on's object store (code/utils/objectstore): whole
// objects by key, on a local directory for one replica and the dev loop, or
// on any S3-compatible bucket when every replica must reach what another
// took. <PREFIX>_BLOB_STORE picks one, the prefix the add-on's own (AGENTS,
// APPS).
package blobs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/railgrid/railgrid/pkg/addons/code/utils/objectstore"
)

// Store is where blobs are kept.
type Store = objectstore.Backend

// The variables FromEnv reads, each after the add-on's prefix and an
// underscore: AGENTS_BLOB_STORE, APPS_BLOB_STORE.
const (
	// EnvStore is "file" (the default) or "s3".
	EnvStore = "BLOB_STORE"
	// EnvDir is the directory of the file store; default a directory of the
	// system's temporary one, which a restart may lose.
	EnvDir = "BLOB_DIR"
	// EnvS3Endpoint, EnvS3Bucket, ... configure the S3 store, as the code
	// add-on's CODE_S3_* do. Without the keys the AWS chain is used.
	EnvS3Endpoint        = "S3_ENDPOINT"
	EnvS3Bucket          = "S3_BUCKET"
	EnvS3Region          = "S3_REGION"
	EnvS3Prefix          = "S3_PREFIX"
	EnvS3AccessKeyID     = "S3_ACCESS_KEY_ID"
	EnvS3SecretAccessKey = "S3_SECRET_ACCESS_KEY"
	EnvS3UseSSL          = "S3_USE_SSL"
	EnvS3CreateBucket    = "S3_CREATE_BUCKET"
)

// FromEnv is the store <prefix>_BLOB_STORE names, and a line saying which.
// The file store's default directory is named after the prefix.
func FromEnv(ctx context.Context, prefix string) (Store, string, error) {
	env := func(name string) string { return os.Getenv(prefix + "_" + name) }
	switch kind := strings.ToLower(strings.TrimSpace(env(EnvStore))); kind {
	case "", "file":
		dir := strings.TrimSpace(env(EnvDir))
		if dir == "" {
			dir = filepath.Join(os.TempDir(), "railgrid-"+strings.ToLower(prefix)+"-blobs")
		}
		d, err := NewDir(dir)
		return d, "attachments are kept in " + dir + ": one replica only", err
	case "s3":
		useSSL := true
		if v := strings.TrimSpace(env(EnvS3UseSSL)); v != "" {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, "", fmt.Errorf("%s_%s=%q: %w", prefix, EnvS3UseSSL, v, err)
			}
			useSSL = b
		}
		cfg := objectstore.S3Config{
			Endpoint:        env(EnvS3Endpoint),
			Bucket:          env(EnvS3Bucket),
			Region:          env(EnvS3Region),
			Prefix:          env(EnvS3Prefix),
			AccessKeyID:     env(EnvS3AccessKeyID),
			SecretAccessKey: env(EnvS3SecretAccessKey),
			UseSSL:          useSSL,
			CreateBucket:    env(EnvS3CreateBucket) == "true",
		}
		s3, err := objectstore.NewS3(ctx, cfg)
		return s3, "attachments are kept in bucket " + cfg.Bucket, err
	default:
		return nil, "", fmt.Errorf("%s_%s=%q: want file or s3", prefix, EnvStore, kind)
	}
}

// Dir is a Store on a local directory: one file per key, written whole.
type Dir struct {
	root string
}

var _ Store = (*Dir)(nil)

// NewDir is a Dir at root, created if it is not there.
func NewDir(root string) (*Dir, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &Dir{root: root}, nil
}

// path is key's file. A key that would leave the root is refused.
func (d *Dir) path(key string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(key))
	if key == "" || filepath.IsAbs(clean) || clean == "." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || clean == ".." {
		return "", fmt.Errorf("blob key %q is not a relative path", key)
	}
	return filepath.Join(d.root, clean), nil
}

func (d *Dir) Put(ctx context.Context, key string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".put-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func (d *Dir) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := d.path(key)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, objectstore.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if info.Size() > objectstore.MaxObjectBytes {
		return nil, objectstore.ErrTooLarge
	}
	return os.ReadFile(p)
}

func (d *Dir) Stat(ctx context.Context, key string) (objectstore.Object, error) {
	if err := ctx.Err(); err != nil {
		return objectstore.Object{}, err
	}
	p, err := d.path(key)
	if err != nil {
		return objectstore.Object{}, err
	}
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return objectstore.Object{}, objectstore.ErrNotFound
	}
	if err != nil {
		return objectstore.Object{}, err
	}
	return objectstore.Object{Key: key, Size: info.Size(), LastModified: info.ModTime()}, nil
}

func (d *Dir) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := d.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (d *Dir) List(ctx context.Context, prefix string, fn func(objectstore.Object) error) error {
	return filepath.WalkDir(d.root, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".put-") {
			return nil
		}
		rel, err := filepath.Rel(d.root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return fn(objectstore.Object{Key: key, Size: info.Size(), LastModified: info.ModTime()})
	})
}
