package seedanceassets

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	kindGroup    = "group"
	kindImage    = "image"
	providerRuty = "ruty"
)

// Each row is a customer-owned resource. An empty UpstreamID represents a
// create that has not been acknowledged locally and can be safely retried.
type resource struct {
	ID          string `gorm:"size:36;primaryKey"`
	OwnerID     int    `gorm:"not null;index:idx_modelspan_asset_list,priority:1"`
	Kind        string `gorm:"size:12;not null;index:idx_modelspan_asset_list,priority:2"`
	GroupID     string `gorm:"size:36;not null;index:idx_modelspan_asset_list,priority:3"`
	Provider    string `gorm:"size:24;not null"`
	ChannelID   int    `gorm:"not null"`
	AccountHash string `gorm:"size:64;not null"`
	RequestKey  string `gorm:"size:64;not null;uniqueIndex"`
	PayloadHash string `gorm:"size:64;not null"`
	UpstreamID  string `gorm:"size:36;not null"`
	UpstreamURI string `gorm:"size:512;not null"`
	Name        string `gorm:"size:64;not null"`
	Description string `gorm:"size:512;not null"`
	Status      string `gorm:"size:20;not null"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (resource) TableName() string { return "modelspan_seedance_assets" }

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func isUUID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && parsed.String() == value && parsed != uuid.Nil
}

func owned(db *gorm.DB, owner int, kind, id string) (resource, error) {
	var row resource
	if !isUUID(id) {
		return row, gorm.ErrRecordNotFound
	}
	err := db.Where("id = ? AND owner_id = ? AND kind = ? AND upstream_id <> ''", id, owner, kind).Take(&row).Error
	return row, err
}

func create(db *gorm.DB, req *http.Request, client rutyClient, row resource, path, idempotencyKey string, payload any) (resource, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return resource{}, err
	}
	row.ID = uuid.NewString()
	row.PayloadHash = digest(string(body))
	row.RequestKey = digest(fmt.Sprintf("modelspan:seedance:%s:%d:%s:%s", row.Provider, row.OwnerID, row.Kind, idempotencyKey))
	row.ChannelID = client.channelID
	row.AccountHash = client.accountHash
	if err := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "request_key"}}, DoNothing: true}).Create(&row).Error; err != nil {
		return resource{}, err
	}
	var saved resource
	if err := db.Where("request_key = ?", row.RequestKey).Take(&saved).Error; err != nil {
		return resource{}, err
	}
	if saved.PayloadHash != row.PayloadHash || saved.GroupID != row.GroupID {
		return resource{}, problem(http.StatusConflict, "idempotency_conflict", "Idempotency-Key was used for a different request")
	}
	if saved.UpstreamID != "" {
		return saved, nil
	}
	if !client.matches(saved) {
		return resource{}, problem(http.StatusServiceUnavailable, "asset_account_unavailable", "The original asset account is unavailable")
	}
	remote, err := client.call(req.Context(), http.MethodPost, path, saved.RequestKey, body)
	if err != nil {
		return resource{}, err
	}
	if !isUUID(remote.ID) || (row.Kind == kindImage && !validRemoteImage(remote)) {
		return resource{}, invalidResponse()
	}
	updates := map[string]any{"upstream_id": remote.ID}
	if row.Kind == kindImage {
		updates["status"] = remote.Status
		updates["upstream_uri"] = remote.activeURI()
	}
	if err := db.Model(&resource{}).Where("id = ? AND upstream_id = ''", saved.ID).Updates(updates).Error; err != nil {
		return resource{}, err
	}
	if err := db.Where("id = ?", saved.ID).Take(&saved).Error; err != nil {
		return resource{}, err
	}
	if saved.UpstreamID != remote.ID {
		return resource{}, errors.New("conflicting upstream resource identifiers")
	}
	return saved, nil
}
