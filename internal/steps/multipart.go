package steps

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
)

type uploadDirKey struct{}

// WithUploadDir confines multipart file selection to the operator's upload folder.
func WithUploadDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, uploadDirKey{}, dir)
}

const maxMultipart = 10 << 20

type multipartBuffer struct{ Buffer bytes.Buffer }

func (b *multipartBuffer) Write(p []byte) (int, error) {
	if len(p) > maxMultipart-b.Buffer.Len() {
		return 0, errors.New("multipart exceeds 10 MiB")
	}
	return b.Buffer.Write(p)
}

func multipartBody(ctx context.Context, raw any) (io.Reader, string, error) {
	in, err := asInput(raw)
	if err != nil {
		return nil, "", err
	}
	var buf multipartBuffer
	w := multipart.NewWriter(&buf)
	for _, kind := range []string{"fields", "files"} {
		values, keys, err := in.textMap(kind)
		if err != nil {
			return nil, "", err
		}
		for _, key := range keys {
			if err := ctx.Err(); err != nil {
				return nil, "", err
			}
			if strings.ContainsAny(key, "\r\n\x00") {
				return nil, "", errors.New("invalid multipart field name")
			}
			if kind == "fields" {
				err = w.WriteField(key, values[key])
			} else {
				err = uploadFile(ctx, w, key, values[key])
			}
			if err != nil {
				return nil, "", err
			}
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return bytes.NewReader(buf.Buffer.Bytes()), w.FormDataContentType(), nil
}

func safeUpload(name string) bool {
	return filepath.IsLocal(name) && name != "." && !strings.ContainsAny(name, "/\\:\r\n\x00")
}

func uploadFile(ctx context.Context, w *multipart.Writer, key, name string) error {
	dir, _ := ctx.Value(uploadDirKey{}).(string)
	invalid := errors.New("multipart files must be regular files directly inside uploads")
	if dir == "" || !safeUpload(name) {
		return invalid
	}
	folder, err := os.Lstat(dir)
	if err != nil || !folder.IsDir() {
		return invalid
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return invalid
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return invalid
	}
	f, err := root.Open(name)
	if err != nil {
		return invalid
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return invalid
	}
	part, err := w.CreateFormFile(key, name)
	if err != nil {
		return err
	}
	_, err = io.Copy(part, io.LimitReader(f, maxMultipart+1))
	return err
}
