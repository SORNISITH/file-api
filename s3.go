package fileapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// S3 [Public]: saves files in Amazon S3, Cloudflare R2, MinIO or another S3 storage.
type S3 struct {
	Endpoint  string // "https://s3.eu-central-1.amazonaws.com"
	Region    string // "eu-central-1", R2 and MinIO: "us-east-1" (default)
	Bucket    string // "my-bucket", must exist and stay private
	Folder    string // "uploads", optional
	AccessKey string
	SecretKey string
}

var _ Store = S3{}

// No limit for the whole request, a big file needs time.
var s3Client = &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: time.Minute, MaxIdleConnsPerHost: 20, IdleConnTimeout: 90 * time.Second}}

// S3FromEnv [Public]: reads S3_ENDPOINT, S3_REGION, S3_BUCKET, S3_ACCESS_KEY and S3_SECRET_KEY.
func S3FromEnv() S3 {
	env := func(name string) string { return strings.TrimSpace(os.Getenv(name)) }
	return S3{Endpoint: env("S3_ENDPOINT"), Region: env("S3_REGION"), Bucket: env("S3_BUCKET"), AccessKey: env("S3_ACCESS_KEY"), SecretKey: env("S3_SECRET_KEY")}
}

// Check [Public]: reports missing settings.
func (s S3) Check() error {
	if u, err := url.Parse(s.Endpoint); err != nil || u.Host == "" || s.Bucket == "" || s.AccessKey == "" || s.SecretKey == "" {
		return errors.New("file-api: S3 needs Endpoint, Bucket, AccessKey and SecretKey")
	}
	return nil
}

// Save [Public]: uploads a file.
func (s S3) Save(ctx context.Context, id string, content io.Reader) error {
	// S3 must know the size first, so the content waits in a temporary file.
	file, err := os.CreateTemp("", "file-api-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	size, err := io.Copy(file, content)
	if err != nil {
		return err
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	response, err := s.send(ctx, http.MethodPut, id, io.NopCloser(file), size, 0)
	if err != nil {
		return err
	}
	return response.Body.Close()
}

// Open [Public]: downloads a file; the content is also an io.Seeker, so a video can start in the middle.
func (s S3) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	response, err := s.send(ctx, http.MethodGet, id, nil, 0, 0)
	if err != nil {
		return nil, err
	}
	if response.ContentLength < 0 {
		return response.Body, nil
	}
	return &s3File{ctx: ctx, store: s, id: id, size: response.ContentLength, body: response.Body}, nil
}

// s3File [Private]: a file that is downloaded from the place where it is read.
type s3File struct {
	ctx           context.Context
	store         S3
	id            string
	size, at, got int64 // got: the place of body
	body          io.ReadCloser
}

// Seek [Public]: moves the place, the next Read downloads from there.
func (f *s3File) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += f.at
	case io.SeekEnd:
		offset += f.size
	}
	if offset < 0 {
		return 0, errors.New("s3: wrong place in the file")
	}
	f.at = offset
	return offset, nil
}

// Read [Public]: reads from the current place.
func (f *s3File) Read(p []byte) (int, error) {
	if f.at >= f.size {
		return 0, io.EOF
	}
	if f.at != f.got {
		_ = f.body.Close()
		response, err := f.store.send(f.ctx, http.MethodGet, f.id, nil, 0, f.at)
		if err != nil {
			f.body, f.got = http.NoBody, -1
			return 0, err
		}
		f.body, f.got = response.Body, f.at
	}
	n, err := f.body.Read(p)
	f.at += int64(n)
	f.got = f.at
	return n, err
}

// Close [Public]: ends the download.
func (f *s3File) Close() error { return f.body.Close() }

// Delete [Public]: deletes a file, a missing file is fine.
func (s S3) Delete(ctx context.Context, id string) error {
	response, err := s.send(ctx, http.MethodDelete, id, nil, 0, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return response.Body.Close()
}

// List [Public]: calls each with the ID of every file in the bucket and Folder.
func (s S3) List(ctx context.Context, each func(id string) error) error {
	folder := strings.Trim(s.Folder, "/")
	if folder != "" {
		folder += "/"
	}
	all := s
	all.Folder = "" // the list is a question to the bucket
	query := url.Values{"list-type": {"2"}, "prefix": {folder}}
	for {
		// The signature wants %20, not +.
		response, err := all.send(ctx, http.MethodGet, "?"+strings.ReplaceAll(query.Encode(), "+", "%20"), nil, 0, 0)
		if err != nil {
			return err
		}
		var page struct {
			Contents []struct{ Key string }
			Next     string `xml:"NextContinuationToken"`
		}
		err = xml.NewDecoder(response.Body).Decode(&page)
		response.Body.Close()
		if err != nil {
			return fmt.Errorf("s3: list: %w", err)
		}
		for _, file := range page.Contents {
			if err := each(strings.TrimPrefix(file.Key, folder)); err != nil {
				return err
			}
		}
		if page.Next == "" {
			return nil
		}
		query.Set("continuation-token", page.Next)
	}
}

// CreateBucket [Public]: creates the private bucket on your own MinIO, an existing one is fine.
func (s S3) CreateBucket(ctx context.Context) error {
	s.Folder = ""
	response, err := s.send(ctx, http.MethodHead, "", nil, 0, 0)
	if errors.Is(err, os.ErrNotExist) {
		response, err = s.send(ctx, http.MethodPut, "", nil, 0, 0)
	}
	if err != nil {
		return err
	}
	return response.Body.Close()
}

// send [Private]: sends a signed request; without id for the bucket, from is the first byte of a download.
func (s S3) send(ctx context.Context, method, id string, body io.ReadCloser, size, from int64) (*http.Response, error) {
	path := []string{strings.TrimRight(s.Endpoint, "/"), s.Bucket}
	if !strings.HasPrefix(id, "?") { // only List asks with a query, in a name these signs are letters
		id = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23").Replace(id)
	}
	if folder := strings.Trim(s.Folder, "/"); folder != "" {
		path = append(path, folder)
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.Replace(strings.TrimRight(strings.Join(append(path, id), "/"), "/"), "/?", "?", 1), body)
	if err != nil {
		return nil, err
	}
	request.ContentLength = size
	if size == 0 {
		request.Body = nil
	}
	if from > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", from))
	}
	s.sign(request, time.Now().UTC())
	response, err := s3Client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 300 && (from == 0 || response.StatusCode == http.StatusPartialContent) {
		return response, nil
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("s3: %s: %w", id, os.ErrNotExist)
	}
	answer, _ := io.ReadAll(io.LimitReader(response.Body, 1000))
	return nil, fmt.Errorf("s3: %s: %s", response.Status, answer)
}

// sign [Private]: adds the AWS signature version 4.
func (s S3) sign(r *http.Request, now time.Time) {
	const payload = "UNSIGNED-PAYLOAD"
	region := s.Region
	if region == "" {
		region = "us-east-1"
	}
	stamp, day := now.Format("20060102T150405Z"), now.Format("20060102")
	r.Header.Set("X-Amz-Date", stamp)
	r.Header.Set("X-Amz-Content-Sha256", payload)
	const signed = "host;x-amz-content-sha256;x-amz-date"
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, "host:" + r.URL.Host, "x-amz-content-sha256:" + payload, "x-amz-date:" + stamp, "", signed, payload}, "\n")
	hash := sha256.Sum256([]byte(canonical))
	scope := day + "/" + region + "/s3/aws4_request"
	text := "AWS4-HMAC-SHA256\n" + stamp + "\n" + scope + "\n" + hex.EncodeToString(hash[:])
	key := []byte("AWS4" + s.SecretKey)
	for _, part := range []string{day, region, "s3", "aws4_request", text} {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(part))
		key = mac.Sum(nil)
	}
	r.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+hex.EncodeToString(key))
}
