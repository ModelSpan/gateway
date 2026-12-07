package arkvideo

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

var (
	callbackPolicy = common.SSRFProtection{}
	callbackOnce   sync.Once
	callbackClient = &http.Client{
		Transport: &http.Transport{
			DialContext: dialCallback, TLSHandshakeTimeout: 4 * time.Second,
			IdleConnTimeout: 30 * time.Second, MaxIdleConns: 16,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Timeout:       5 * time.Second,
	}
)

func validateCallbackURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || len(raw) > 2048 || u.User != nil || u.Fragment != "" || u.Hostname() == "" ||
		strings.Contains(u.Hostname(), "%") || strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), "localhost") ||
		strings.HasSuffix(strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), ".localhost") {
		return errors.New("invalid callback URL")
	}
	return callbackPolicy.ValidateURL(raw)
}

// Connect only to the public IP we validated. Never delegate this request to
// an environment proxy or follow a redirect with the customer's video URL.
func dialCallback(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		if addr.Zone != "" || !callbackPolicy.IsIPAccessAllowed(addr.IP) {
			return nil, errors.New("callback requires a public network address")
		}
	}
	dialer := net.Dialer{Timeout: 4 * time.Second}
	for _, addr := range addrs {
		var c net.Conn
		c, err = dialer.DialContext(ctx, network, net.JoinHostPort(addr.IP.String(), port))
		if err == nil {
			return c, nil
		}
	}
	if err == nil {
		err = errors.New("callback has no public address")
	}
	return nil, err
}

func startCallbackWorker() {
	callbackOnce.Do(func() {
		go func() {
			for {
				if err := sendDueCallbacks(model.DB, time.Now(), callbackClient); err != nil {
					common.SysError("ModelSpan video callback queue unavailable")
				}
				time.Sleep(2 * time.Second)
			}
		}()
	})
}

func sendDueCallbacks(db *gorm.DB, now time.Time, client *http.Client) error {
	var jobs []order
	if err := db.Where("callback_next_at >= 0 AND callback_next_at <= ? AND callback_url <> ''", now.Unix()).
		Order("callback_next_at ASC").Limit(32).Find(&jobs).Error; err != nil {
		return err
	}
	var wg sync.WaitGroup
	workers := make(chan struct{}, 8)
	for _, job := range jobs {
		workers <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-workers; wg.Done() }()
			if err := deliverCallback(db, job, time.Now(), client); err != nil {
				common.SysError("ModelSpan video callback state could not be saved")
			}
		}()
	}
	wg.Wait()
	return nil
}

// A database lease survives process restarts. Keep a pending body until the
// recipient acknowledges it or its retry budget is exhausted.
func deliverCallback(db *gorm.DB, job order, now time.Time, client *http.Client) error {
	row := func() *gorm.DB {
		return db.Model(&order{}).Where("task_id = ? AND owner_id = ?", job.TaskID, job.OwnerID)
	}
	lease := now.Add(time.Minute).Unix()
	claim := row().Where("callback_next_at = ?", job.CallbackNextAt).Update("callback_next_at", lease)
	if claim.Error != nil || claim.RowsAffected == 0 {
		return claim.Error
	}
	leased := func() *gorm.DB { return row().Where("callback_next_at = ?", lease) }
	if now.Sub(job.CreatedAt) > 7*24*time.Hour {
		return leased().Updates(map[string]any{"callback_next_at": -1, "callback_payload": nil, "callback_url": ""}).Error
	}
	if job.CallbackPending == "" {
		task, err := syncOrder(db, &job)
		if err != nil || task == nil {
			return leased().Update("callback_next_at", now.Add(5*time.Second).Unix()).Error
		}
		var body map[string]any
		switch {
		case job.CallbackFormat == "openai_video":
			body, err = openAISnapshot(task)
		case job.OfficialID != nil:
			body, err = officialSnapshot(task, *job.OfficialID)
		default:
			return leased().Update("callback_next_at", now.Add(5*time.Second).Unix()).Error
		}
		if err != nil {
			return leased().Update("callback_next_at", now.Add(5*time.Second).Unix()).Error
		}
		status, ok := body["status"].(string)
		if !ok || status == "" || status == job.CallbackState {
			return leased().Update("callback_next_at", now.Add(5*time.Second).Unix()).Error
		}
		job.CallbackPending = status
		job.CallbackPayload, err = common.Marshal(body)
		if err != nil {
			return err
		}
		w := leased().Updates(map[string]any{"callback_pending": status, "callback_payload": job.CallbackPayload})
		if w.Error != nil || w.RowsAffected == 0 {
			return w.Error
		}
	}
	success := postCallback(client, job.CallbackURL, job.CallbackPayload)
	job.CallbackAttempts++
	if !success && job.CallbackAttempts < 4 {
		delay := time.Duration(1<<job.CallbackAttempts) * time.Second
		return leased().Updates(map[string]any{"callback_attempts": job.CallbackAttempts, "callback_next_at": now.Add(delay).Unix()}).Error
	}
	next := now.Unix()
	values := map[string]any{"callback_attempts": 0, "callback_pending": "", "callback_payload": nil, "callback_state": job.CallbackPending}
	switch job.CallbackPending {
	case "succeeded", "completed", "failed", "cancelled", "expired":
		next = -1
		values["callback_url"] = ""
	}
	values["callback_next_at"] = next
	return leased().Updates(values).Error
}

func postCallback(client *http.Client, address string, payload []byte) bool {
	if address == "" || validateCallbackURL(address) != nil {
		return false
	}
	req, err := http.NewRequest(http.MethodPost, address, bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
