package s3

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// Config configures the pure-Go S3/MinIO/COS/OSS SigV4 artifact store.
type Config struct {
	Endpoint         string // e.g. "http://minio:9000" or "https://cos.ap-shanghai.myqcloud.com"
	PublicURL        string // optional public endpoint used for presigned URLs if different from internal Endpoint
	Region           string // default "us-east-1"
	Bucket           string
	AccessKey        string
	SecretKey        string
	SessionToken     string
	VirtualHostStyle bool // auto-enabled for myqcloud.com / aliyuncs.com or <bucket>.<host>
	HTTPClient       *http.Client
	Now              func() time.Time
}

// Store implements seams.ArtifactStore and direct PutObject/GetObject via pure-Go AWS SigV4.
type Store struct {
	endpoint         *url.URL
	publicURL        *url.URL
	region           string
	bucket           string
	accessKey        string
	secretKey        string
	sessionToken     string
	virtualHostStyle bool
	httpClient       *http.Client
	now              func() time.Time
}

var _ seams.ArtifactStore = (*Store)(nil)

func detectVirtualHostStyle(u *url.URL, bucket string, explicit bool) bool {
	if explicit {
		return true
	}
	h := strings.ToLower(u.Hostname())
	if strings.HasSuffix(h, ".myqcloud.com") || strings.HasSuffix(h, ".aliyuncs.com") {
		return true
	}
	if bucket != "" && strings.HasPrefix(h, strings.ToLower(bucket)+".") {
		return true
	}
	return false
}

func applyVirtualHost(u *url.URL, bucket string, virtualHost bool) *url.URL {
	cp := *u
	if !virtualHost || bucket == "" {
		return &cp
	}
	if !strings.HasPrefix(strings.ToLower(cp.Host), strings.ToLower(bucket)+".") {
		cp.Host = bucket + "." + cp.Host
	}
	return &cp
}

// InferRegionFromEndpoint extracts region from cloud S3 endpoints such as cos.ap-shanghai.myqcloud.com.
func InferRegionFromEndpoint(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	if idx := strings.Index(h, ".cos."); idx >= 0 {
		rest := h[idx+len(".cos."):]
		if dot := strings.Index(rest, "."); dot > 0 {
			return rest[:dot]
		}
	}
	if strings.HasPrefix(h, "cos.") {
		rest := strings.TrimPrefix(h, "cos.")
		if dot := strings.Index(rest, "."); dot > 0 {
			return rest[:dot]
		}
	}
	return ""
}

// New creates a new SigV4 S3/MinIO/COS/OSS artifact store.
func New(cfg Config) (*Store, error) {
	ep, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/"))
	if err != nil || ep.Scheme == "" || ep.Host == "" {
		return nil, fmt.Errorf("invalid s3 endpoint %q", cfg.Endpoint)
	}
	pub := ep
	if strings.TrimSpace(cfg.PublicURL) != "" {
		p, err := url.Parse(strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/"))
		if err != nil || p.Scheme == "" || p.Host == "" {
			return nil, fmt.Errorf("invalid s3 public url %q", cfg.PublicURL)
		}
		pub = p
	}
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = InferRegionFromEndpoint(cfg.Endpoint)
	}
	if region == "" {
		region = InferRegionFromEndpoint(cfg.PublicURL)
	}
	if region == "" {
		region = "us-east-1"
	}
	bucket := strings.Trim(strings.TrimSpace(cfg.Bucket), "/")
	if bucket == "" {
		return nil, fmt.Errorf("s3 bucket is required")
	}
	vh := detectVirtualHostStyle(ep, bucket, cfg.VirtualHostStyle) || detectVirtualHostStyle(pub, bucket, false)
	ep = applyVirtualHost(ep, bucket, vh)
	pub = applyVirtualHost(pub, bucket, vh)

	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Store{
		endpoint:         ep,
		publicURL:        pub,
		region:           region,
		bucket:           bucket,
		accessKey:        cfg.AccessKey,
		secretKey:        cfg.SecretKey,
		sessionToken:     cfg.SessionToken,
		virtualHostStyle: vh,
		httpClient:       hc,
		now:              nowFn,
	}, nil
}

// ValidateUserKey strictly enforces that key is scoped under users/{userID}/...
// and contains no path traversal or cross-user escapes.
func ValidateUserKey(userID, key string, allowExactPrefix bool) error {
	if userID == "" || strings.ContainsAny(userID, "/\\\x00") || userID == "." || userID == ".." {
		return seams.ErrForbidden
	}
	if key == "" || strings.HasPrefix(key, "/") || strings.ContainsAny(key, "\\\x00") {
		return seams.ErrForbidden
	}
	parts := strings.Split(key, "/")
	for _, seg := range parts {
		if seg == ".." || seg == "." {
			return seams.ErrForbidden
		}
	}
	cleaned := path.Clean(key)
	wantPrefix := "users/" + userID + "/"
	if allowExactPrefix && (cleaned == "users/"+userID || strings.HasPrefix(cleaned, wantPrefix)) {
		return nil
	}
	if !strings.HasPrefix(cleaned, wantPrefix) || len(cleaned) <= len(wantPrefix) {
		return seams.ErrForbidden
	}
	return nil
}

func (s *Store) PresignPut(ctx context.Context, userID, key string, maxBytes int64, ttl time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateUserKey(userID, key, false); err != nil {
		return "", err
	}
	return s.presign(http.MethodPut, key, ttl)
}

func (s *Store) PresignGet(ctx context.Context, userID, key string, ttl time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateUserKey(userID, key, false); err != nil {
		return "", err
	}
	return s.presign(http.MethodGet, key, ttl)
}

func (s *Store) presign(method, key string, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	expiresSec := int64(ttl.Seconds())
	if expiresSec < 1 {
		expiresSec = 1
	}
	if expiresSec > 7*24*3600 {
		expiresSec = 7 * 24 * 3600
	}

	now := s.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.region)

	canonicalURI := buildCanonicalURI(s.publicURL.Path, s.bucket, key, s.virtualHostStyle)
	qParams := map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    s.accessKey + "/" + scope,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       strconv.FormatInt(expiresSec, 10),
		"X-Amz-SignedHeaders": "host",
	}
	if s.sessionToken != "" {
		qParams["X-Amz-Security-Token"] = s.sessionToken
	}
	canonicalQuery := buildCanonicalQuery(qParams)
	canonicalHeaders := "host:" + s.publicURL.Host + "\n"
	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(deriveSigningKey(s.secretKey, dateStamp, s.region, "s3"), []byte(stringToSign)))

	return fmt.Sprintf("%s://%s%s?%s&X-Amz-Signature=%s",
		s.publicURL.Scheme, s.publicURL.Host, canonicalURI, canonicalQuery, sig), nil
}

// PutObject uploads data directly to S3/MinIO with SigV4 header signing.
func (s *Store) PutObject(ctx context.Context, userID, key string, data []byte, contentType string) error {
	if err := ValidateUserKey(userID, key, false); err != nil {
		return err
	}
	req, err := s.newSignedRequest(ctx, http.MethodPut, key, nil, data, contentType)
	if err != nil {
		return err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("s3 put %s: HTTP %d: %s", key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// GetObject downloads an object from S3/MinIO with SigV4 header signing.
func (s *Store) GetObject(ctx context.Context, userID, key string) ([]byte, error) {
	return s.GetObjectLimited(ctx, userID, key, math.MaxInt64)
}

// GetObjectLimited probes one byte beyond the limit without trusting object metadata.
func (s *Store) GetObjectLimited(ctx context.Context, userID, key string, maxBytes int64) ([]byte, error) {
	if maxBytes < 0 {
		return nil, fmt.Errorf("negative object size limit")
	}
	if err := ValidateUserKey(userID, key, false); err != nil {
		return nil, err
	}
	req, err := s.newSignedRequest(ctx, http.MethodGet, key, nil, nil, "")
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, seams.ErrNotFound
	}
	var body io.Reader = resp.Body
	if maxBytes < math.MaxInt64 {
		body = io.LimitReader(body, maxBytes+1)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(body, 4096))
		return nil, fmt.Errorf("s3 get %s: HTTP %d: %s", key, resp.StatusCode, strings.TrimSpace(string(detail)))
	}
	data, err := io.ReadAll(body)
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("object exceeds %d bytes", maxBytes)
	}
	return data, err
}

type listObjectsV2Resp struct {
	Contents []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
}

// DeletePrefix lists all objects under prefix (scoped to users/{userID}/...) and deletes them.
func (s *Store) DeletePrefix(ctx context.Context, userID, prefix string) error {
	if err := ValidateUserKey(userID, prefix, true); err != nil {
		return err
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	var contToken string
	for {
		q := map[string]string{
			"list-type": "2",
			"prefix":    prefix,
		}
		if contToken != "" {
			q["continuation-token"] = contToken
		}
		req, err := s.newSignedRequest(ctx, http.MethodGet, "", q, nil, "")
		if err != nil {
			return err
		}
		resp, err := s.httpClient.Do(req)
		if err != nil {
			return err
		}
		raw, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return readErr
		}
		if resp.StatusCode == http.StatusNotFound {
			return nil
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("s3 list prefix %s: HTTP %d: %s", prefix, resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		var parsed listObjectsV2Resp
		if err := xml.Unmarshal(raw, &parsed); err != nil {
			return fmt.Errorf("decode s3 list response: %w", err)
		}
		for _, obj := range parsed.Contents {
			if err := ValidateUserKey(userID, obj.Key, false); err != nil {
				continue
			}
			delReq, err := s.newSignedRequest(ctx, http.MethodDelete, obj.Key, nil, nil, "")
			if err != nil {
				return err
			}
			delResp, err := s.httpClient.Do(delReq)
			if err != nil {
				return err
			}
			_ = delResp.Body.Close()
			if delResp.StatusCode >= 400 && delResp.StatusCode != http.StatusNotFound {
				return fmt.Errorf("s3 delete %s: HTTP %d", obj.Key, delResp.StatusCode)
			}
		}
		if !parsed.IsTruncated || parsed.NextContinuationToken == "" {
			break
		}
		contToken = parsed.NextContinuationToken
	}
	return nil
}

// EnsureBucket verifies the bucket is accessible (HEAD first for cloud COS/OSS) and creates it if missing.
func (s *Store) EnsureBucket(ctx context.Context) error {
	if headReq, err := s.newSignedRequest(ctx, http.MethodHead, "", nil, nil, ""); err == nil {
		if headResp, herr := s.httpClient.Do(headReq); herr == nil {
			_ = headResp.Body.Close()
			if headResp.StatusCode >= 200 && headResp.StatusCode < 300 {
				return nil
			}
		}
	}
	req, err := s.newSignedRequest(ctx, http.MethodPut, "", nil, nil, "")
	if err != nil {
		return err
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return err
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusConflict || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if strings.Contains(string(raw), "BucketAlreadyOwnedByYou") || strings.Contains(string(raw), "BucketAlreadyExists") {
		return nil
	}
	return fmt.Errorf("s3 create bucket %s: HTTP %d: %s", s.bucket, resp.StatusCode, strings.TrimSpace(string(raw)))
}

func (s *Store) newSignedRequest(ctx context.Context, method, key string, query map[string]string, payload []byte, contentType string) (*http.Request, error) {
	now := s.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.region)

	canonicalURI := buildCanonicalURI(s.endpoint.Path, s.bucket, key, s.virtualHostStyle)
	canonicalQuery := buildCanonicalQuery(query)
	fullURL := fmt.Sprintf("%s://%s%s", s.endpoint.Scheme, s.endpoint.Host, canonicalURI)
	if canonicalQuery != "" {
		fullURL += "?" + canonicalQuery
	}

	var body io.Reader
	if len(payload) > 0 {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
	if err != nil {
		return nil, err
	}
	if len(payload) > 0 {
		req.ContentLength = int64(len(payload))
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	payloadHash := sha256Hex(payload)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("X-Amz-Date", amzDate)
	if s.sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", s.sessionToken)
	}

	headerMap := map[string]string{
		"host":                 s.endpoint.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if s.sessionToken != "" {
		headerMap["x-amz-security-token"] = s.sessionToken
	}
	keys := make([]string, 0, len(headerMap))
	for k := range headerMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHeaders strings.Builder
	for _, k := range keys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(headerMap[k])
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	sig := hex.EncodeToString(hmacSHA256(deriveSigningKey(s.secretKey, dateStamp, s.region, "s3"), []byte(stringToSign)))
	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.accessKey, scope, signedHeaders, sig)
	req.Header.Set("Authorization", authHeader)
	return req, nil
}

func buildCanonicalURI(basePath, bucket, key string, virtualHost bool) string {
	var segs []string
	for _, part := range strings.Split(strings.Trim(basePath, "/"), "/") {
		if part != "" {
			segs = append(segs, awsURIEncode(part))
		}
	}
	if !virtualHost && bucket != "" {
		segs = append(segs, awsURIEncode(bucket))
	}
	if key != "" {
		for _, part := range strings.Split(key, "/") {
			segs = append(segs, awsURIEncode(part))
		}
	}
	return "/" + strings.Join(segs, "/")
}

func buildCanonicalQuery(params map[string]string) string {
	if len(params) == 0 {
		return ""
	}
	type kv struct{ k, v string }
	list := make([]kv, 0, len(params))
	for k, v := range params {
		list = append(list, kv{k: awsURIEncode(k), v: awsURIEncode(v)})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].k != list[j].k {
			return list[i].k < list[j].k
		}
		return list[i].v < list[j].v
	})
	parts := make([]string, len(list))
	for i, item := range list {
		parts[i] = item.k + "=" + item.v
	}
	return strings.Join(parts, "&")
}

// awsURIEncode encodes per AWS SigV4 (RFC 3986 unreserved characters untouched).
func awsURIEncode(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key, data []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return mac.Sum(nil)
}

func deriveSigningKey(secretKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretKey), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

// --- MemoryArtifactStore for fast unit/integration tests ---

// MemoryArtifactStore is an in-memory ArtifactStore enforcing the exact same user prefix isolation.
type MemoryArtifactStore struct {
	mu      sync.RWMutex
	baseURL string
	objects map[string][]byte
}

var _ seams.ArtifactStore = (*MemoryArtifactStore)(nil)

// NewMemoryArtifactStore creates an in-memory artifact store.
func NewMemoryArtifactStore(baseURL string) *MemoryArtifactStore {
	if baseURL == "" {
		baseURL = "http://memory-s3.local/artifacts"
	}
	return &MemoryArtifactStore{
		baseURL: strings.TrimRight(baseURL, "/"),
		objects: make(map[string][]byte),
	}
}

func (m *MemoryArtifactStore) PresignPut(ctx context.Context, userID, key string, maxBytes int64, ttl time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateUserKey(userID, key, false); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%s?op=put&max=%d&exp=%d", m.baseURL, key, maxBytes, int64(ttl.Seconds())), nil
}

func (m *MemoryArtifactStore) PresignGet(ctx context.Context, userID, key string, ttl time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := ValidateUserKey(userID, key, false); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%s?op=get&exp=%d", m.baseURL, key, int64(ttl.Seconds())), nil
}

func (m *MemoryArtifactStore) PutObject(ctx context.Context, userID, key string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateUserKey(userID, key, false); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	m.objects[key] = cp
	return nil
}

func (m *MemoryArtifactStore) GetObject(ctx context.Context, userID, key string) ([]byte, error) {
	return m.GetObjectLimited(ctx, userID, key, math.MaxInt64)
}

func (m *MemoryArtifactStore) GetObjectLimited(ctx context.Context, userID, key string, maxBytes int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateUserKey(userID, key, false); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	b, ok := m.objects[key]
	if !ok {
		return nil, seams.ErrNotFound
	}
	if int64(len(b)) > maxBytes {
		return nil, fmt.Errorf("object exceeds %d bytes", maxBytes)
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp, nil
}

func (m *MemoryArtifactStore) DeletePrefix(ctx context.Context, userID, prefix string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateUserKey(userID, prefix, true); err != nil {
		return err
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for k := range m.objects {
		if strings.HasPrefix(k, prefix) {
			delete(m.objects, k)
		}
	}
	return nil
}
