package seedanceassets

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const arkScope = "/cn-beijing/ark/request"
const arkVersion = "2024-01-01"
const arkDate = "20060102T150405Z"

type signatureUse struct {
	Digest    string `gorm:"size:64;primaryKey"`
	ExpiresAt int64  `gorm:"not null;index"`
}

func (signatureUse) TableName() string { return "modelspan_ark_asset_signatures" }

func mac(key []byte, value string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(value))
	return m.Sum(nil)
}

// The SDK secret is domain separated from the parent token. It cannot be used
// as a bearer key. Disabling, deleting or rotating that token revokes the pair.
func sdkPair(t *model.Token) (string, string) {
	return fmt.Sprintf("MSA%d", t.Id), hex.EncodeToString(mac([]byte(t.Key), "modelspan/ark-assets/sdk-secret/v1"))
}

func issueSDKPair(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	t, err := model.GetTokenByIds(common.GetContextKeyInt(c, constant.ContextKeyTokenId), c.GetInt("id"))
	if err != nil {
		arkFailure(c, err)
		return
	}
	ak, sk := sdkPair(t)
	c.JSON(http.StatusOK, gin.H{"AccessKeyId": ak, "SecretAccessKey": sk})
}

func arkSignature(r *http.Request, body []byte, signed []string, sk string) ([]byte, error) {
	date := r.Header.Get("X-Date")
	if len(date) != 16 || !slices.IsSorted(signed) || !slices.Contains(signed, "host") || !slices.Contains(signed, "x-date") {
		return nil, errors.New("invalid signed headers")
	}
	if r.Header.Get("Idempotency-Key") != "" && !slices.Contains(signed, "idempotency-key") {
		return nil, errors.New("unsigned idempotency key")
	}
	hash := digest(string(body))
	if supplied := r.Header.Get("X-Content-Sha256"); supplied != "" && supplied != hash {
		return nil, errors.New("invalid payload digest")
	}
	var headers strings.Builder
	for i, k := range signed {
		if k == "" || strings.ToLower(k) != k || (i > 0 && signed[i-1] == k) {
			return nil, errors.New("invalid header")
		}
		value := r.Host
		if hostname, port, err := net.SplitHostPort(value); err == nil && (port == "443" || port == "80") {
			value = hostname
		}
		if k != "host" {
			values := r.Header.Values(k)
			if len(values) != 1 || values[0] == "" {
				return nil, errors.New("invalid header")
			}
			value = values[0]
		}
		fmt.Fprintf(&headers, "%s:%s\n", k, strings.Join(strings.Fields(value), " "))
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, err
	}
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), strings.ReplaceAll(q.Encode(), "+", "%20"), headers.String(), strings.Join(signed, ";"), hash}, "\n")
	scope := date[:8] + arkScope
	key := mac(mac(mac(mac([]byte(sk), date[:8]), "cn-beijing"), "ark"), "request")
	return mac(key, "HMAC-SHA256\n"+date+"\n"+scope+"\n"+digest(canonical)), nil
}

func signOfficial(r *http.Request, body []byte, ak, sk string) error {
	date := time.Now().UTC().Format(arkDate)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Date", date)
	r.Header.Set("X-Content-Sha256", digest(string(body)))
	signed := []string{"content-type", "host", "x-content-sha256", "x-date"}
	sig, err := arkSignature(r, body, signed, sk)
	if err == nil {
		r.Header.Set("Authorization", fmt.Sprintf("HMAC-SHA256 Credential=%s/%s%s, SignedHeaders=%s, Signature=%x", ak, date[:8], arkScope, strings.Join(signed, ";"), sig))
	}
	return err
}

// Only the Action endpoint accepts V4. Once verified the ordinary token middleware
// still applies the live owner, token expiry, IP, group and model restrictions.
func (l library) authenticateARK(c *gin.Context) {
	h := c.GetHeader("Authorization")
	if !strings.HasPrefix(h, "HMAC-SHA256 ") {
		if !strings.HasPrefix(strings.ToLower(h), "bearer ") || len(c.Request.Header.Values("Authorization")) != 1 {
			arkFailure(c, problem(401, "Unauthorized", "A valid credential is required"))
			return
		}
		c.Request.Header.Del("Sec-WebSocket-Protocol")
		c.Next()
		return
	}
	deny := func() {
		arkFailure(c, problem(401, "SignatureDoesNotMatch", "The request signature is invalid or expired"))
	}
	fields := strings.Split(strings.TrimPrefix(h, "HMAC-SHA256 "), ",")
	if len(fields) != 3 || len(c.Request.Header.Values("Authorization")) != 1 {
		deny()
		return
	}
	cred, ok1 := strings.CutPrefix(strings.TrimSpace(fields[0]), "Credential=MSA")
	signed, ok2 := strings.CutPrefix(strings.TrimSpace(fields[1]), "SignedHeaders=")
	sigText, ok3 := strings.CutPrefix(strings.TrimSpace(fields[2]), "Signature=")
	id, scope, found := strings.Cut(cred, "/")
	tid, err := strconv.Atoi(id)
	stamp, e := time.Parse(arkDate, c.GetHeader("X-Date"))
	now := time.Now()
	if !ok1 || !ok2 || !ok3 || !found || err != nil || tid <= 0 || id != strconv.Itoa(tid) || e != nil || scope != stamp.Format("20060102")+arkScope || now.Sub(stamp) > 5*time.Minute || stamp.Sub(now) > 5*time.Minute {
		deny()
		return
	}
	got, err := hex.DecodeString(sigText)
	if err != nil || len(got) != sha256.Size {
		deny()
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10))
	if err != nil {
		arkFailure(c, problem(400, "InvalidParameter", "The request body exceeds the supported size"))
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	t, err := model.GetTokenById(tid)
	if err != nil {
		deny()
		return
	}
	_, sk := sdkPair(t)
	expected, err := arkSignature(c.Request, body, strings.Split(signed, ";"), sk)
	if err != nil || !hmac.Equal(got, expected) {
		deny()
		return
	}
	if ext := c.GetHeader("X-Idempotency-Key"); ext != "" {
		if c.GetHeader("Idempotency-Key") != "" || !slices.Contains(strings.Split(signed, ";"), "x-idempotency-key") {
			deny()
			return
		}
		c.Request.Header.Set("Idempotency-Key", ext)
	}
	action := c.Query("Action")
	if strings.HasPrefix(action, "Create") || strings.HasPrefix(action, "Update") || strings.HasPrefix(action, "Delete") {
		c.Set("modelspan_ark_signed_write", signatureUse{Digest: digest(hex.EncodeToString(got)), ExpiresAt: stamp.Add(5*time.Minute).Unix() + 1})
	}
	c.Request.Header.Del("Sec-WebSocket-Protocol")
	c.Request.Header.Set("Authorization", "Bearer sk-"+t.Key)
	defer c.Request.Header.Set("Authorization", h)
	c.Next()
}

// Claim writes after validating the parent token and its rate and channel
// limits so revoked SDK keys can never add replay rows.
func (l library) claimSignedWrite(c *gin.Context) error {
	value, ok := c.Get("modelspan_ark_signed_write")
	if !ok {
		return nil
	}
	entry := value.(signatureUse)
	db := l.db.WithContext(c.Request.Context())
	if err := db.Where("expires_at < ?", time.Now().Unix()).Delete(&signatureUse{}).Error; err != nil {
		return err
	}
	if entry.ExpiresAt <= time.Now().Unix() {
		return problem(401, "SignatureDoesNotMatch", "The signed request expired")
	}
	// MySQL can report a matched row as affected for a no-op upsert.
	// An actual insert and primary-key lookup give unambiguous replay handling.
	if err := db.Create(&entry).Error; err != nil {
		var count int64
		if db.Model(&signatureUse{}).Where("digest = ?", entry.Digest).Count(&count).Error == nil && count > 0 {
			return problem(409, "RequestAlreadyProcessed", "This signed request was already received")
		}
		return err
	}
	return nil
}

func arkFailure(c *gin.Context, err error) {
	if w, ok := c.Writer.(*arkGuardWriter); ok {
		c.Writer = w.ResponseWriter
	}
	status, code, message := 500, "InternalError", "The asset operation could not be completed"
	var ae *assetError
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		status, code, message = 404, "ResourceNotFound", "The requested resource was not found"
	case errors.As(err, &ae):
		status, code, message = ae.status, ae.code, ae.message
		if strings.Contains(code, "_") {
			switch status {
			case 400, 415, 422:
				code, message = "InvalidParameter", "The request parameters are invalid"
			case 403:
				code, message = "AccessDenied", "The credential cannot access this operation"
			case 404:
				code, message = "ResourceNotFound", "The requested resource was not found"
			case 409:
				code, message = "Conflict", "The operation conflicts with an existing or pending request"
			case 429:
				code, message = "Throttling", "Too many requests"
			default:
				code, message = "ServiceUnavailable", "The asset operation is temporarily unavailable"
			}
		}
		if ae.retryAfter != "" {
			c.Header("Retry-After", ae.retryAfter)
		}
	}
	meta := arkMetadata(c)
	meta["Error"] = gin.H{"Code": code, "Message": message}
	c.AbortWithStatusJSON(status, gin.H{"ResponseMetadata": meta})
}
func arkMetadata(c *gin.Context) gin.H {
	id := c.GetString(common.RequestIdKey)
	if id == "" {
		id = common.NewRequestId()
	}
	return gin.H{"RequestId": id, "Version": arkVersion, "Region": "cn-beijing", "Service": "ark", "Action": c.Query("Action")}
}

// Adapt gateway authentication and throttling errors before the Action handler
// takes over. Never forward a token, group or channel identifier in diagnostics.
type arkGuardWriter struct {
	gin.ResponseWriter
	c      *gin.Context
	status int
}

func (w *arkGuardWriter) WriteHeader(code int) {
	w.status = code
	if code < 400 {
		w.ResponseWriter.WriteHeader(code)
	}
}
func (w *arkGuardWriter) WriteHeaderNow() {
	if w.status < 400 {
		w.ResponseWriter.WriteHeaderNow()
	}
}
func (w *arkGuardWriter) Write(p []byte) (int, error) {
	if w.status < 400 {
		return w.ResponseWriter.Write(p)
	}
	status := w.status
	w.c.Writer = w.ResponseWriter
	code, message := "AccessDenied", "The credential cannot access this action"
	if status == 401 {
		code, message = "Unauthorized", "The credential is invalid or expired"
	} else if status == 429 {
		code, message = "Throttling", "Too many requests"
	}
	arkFailure(w.c, problem(status, code, message))
	return len(p), nil
}
func (w *arkGuardWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func arkGuard(c *gin.Context) {
	w := &arkGuardWriter{ResponseWriter: c.Writer, c: c}
	c.Writer = w
	c.Next()
	if c.Writer == w && w.status >= 400 && !w.ResponseWriter.Written() {
		_, _ = w.Write(nil)
	}
	c.Writer = w.ResponseWriter
}
func finishARKGuard(c *gin.Context) {
	if w, ok := c.Writer.(*arkGuardWriter); ok {
		c.Writer = w.ResponseWriter
	}
	c.Next()
}
