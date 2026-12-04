package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// Default model: minishlab/potion-multilingual-128M (MIT), pinned to a
// revision and verified by SHA-256. Only the model files are downloaded;
// nothing about the user's mail is sent anywhere.
const (
	DefaultRepo     = "minishlab/potion-multilingual-128M"
	DefaultRevision = "73908c3438cf03b6a01bcb9611d62b23d0726f08"
)

var defaultFiles = []struct{ name, sha256 string }{
	{"tokenizer.json", "19f1909063da3cfe3bd83a782381f040dccea475f4816de11116444a73e1b6a1"},
	{"model.safetensors", "14b5eb39cb4ce5666da8ad1f3dc6be4346e9b2d601c073302fa0a31bf7943397"},
}

// Installed reports whether dir holds a model.
func Installed(dir string) bool {
	for _, f := range defaultFiles {
		if _, err := os.Stat(filepath.Join(dir, f.name)); err != nil {
			return false
		}
	}
	return true
}

// Fetch downloads the default model into dir (skipping files already
// present and verified). progress gets (file, done, total bytes).
func Fetch(ctx context.Context, dir string, progress func(file string, done, total int64)) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, f := range defaultFiles {
		dst := filepath.Join(dir, f.name)
		if sum, err := fileSHA256(dst); err == nil && sum == f.sha256 {
			continue
		}
		url := fmt.Sprintf("https://huggingface.co/%s/resolve/%s/%s", DefaultRepo, DefaultRevision, f.name)
		if err := download(ctx, url, dst, f.sha256, func(d, t int64) {
			if progress != nil {
				progress(f.name, d, t)
			}
		}); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type progressWriter struct {
	done, total int64
	fn          func(done, total int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	p.fn(p.done, p.total)
	return len(b), nil
}

func download(ctx context.Context, url, dst, want string, progress func(done, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "mailsync")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	tmp := dst + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	pw := &progressWriter{total: resp.ContentLength, fn: progress}
	_, err = io.Copy(io.MultiWriter(out, h, pw), resp.Body)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		os.Remove(tmp)
		return fmt.Errorf("checksum mismatch (got %s)", got)
	}
	return os.Rename(tmp, dst)
}
