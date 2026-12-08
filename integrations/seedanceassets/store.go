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
	kindGroup = "group"
	kindImage = "image"
)

// Each row is a customer-owned resource. An empty UpstreamID is a creation
// without a recorded acknowledgement.
type resource struct {
	ID            string  `gorm:"size:36;primaryKey"`
	OwnerID       int     `gorm:"not null;index:idx_modelspan_asset_list,priority:1"`
	Kind          string  `gorm:"size:12;not null;index:idx_modelspan_asset_list,priority:2"`
	GroupID       string  `gorm:"size:36;not null;index:idx_modelspan_asset_list,priority:3"`
	Provider      string  `gorm:"size:24;not null"`
	ChannelID     int     `gorm:"not null"`
	AccountHash   string  `gorm:"size:64;not null"`
	RequestKey    string  `gorm:"size:64;not null;uniqueIndex"`
	PayloadHash   string  `gorm:"size:64;not null"`
	UpstreamID    string  `gorm:"size:36;not null"`
	NativeID      *string `gorm:"size:36;uniqueIndex:idx_modelspan_asset_native_id"`
	PublicProject string  `gorm:"size:64"`
	ArkAccount    string  `gorm:"size:64"`
	UpstreamURI   string  `gorm:"size:512;not null"`
	SourceURL     string  `gorm:"type:text"`
	Name          string  `gorm:"size:64;not null"`
	Description   string  `gorm:"size:512;not null"`
	Status        string  `gorm:"size:20;not null"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

func (resource) TableName() string { return "modelspan_seedance_assets" }

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// This encoding is part of the persisted idempotency contract. Creation and
// verification of historical requests must hash the same bytes.
func assetPayloadHash(payload any) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return digest(string(body)), nil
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

func reserveAsset(db *gorm.DB, channel assetChannel, row resource, idempotencyKey string, payload any) (resource, bool, error) {
	hash, err := assetPayloadHash(payload)
	if err != nil {
		return resource{}, false, err
	}
	row.ID = uuid.NewString()
	row.PayloadHash = hash
	// Keep the original namespace so a retry across a default-channel switch
	// still finds the same reservation and cannot create a second asset.
	row.RequestKey = digest(fmt.Sprintf("modelspan:seedance:%s:%d:%s:%s", providerRuty, row.OwnerID, row.Kind, idempotencyKey))
	row.Provider = channel.provider
	row.ChannelID = channel.id
	row.AccountHash = channel.accountHash
	if err := db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "request_key"}}, DoNothing: true}).Create(&row).Error; err != nil {
		return resource{}, false, err
	}
	var saved resource
	if err := db.Where("request_key = ?", row.RequestKey).Take(&saved).Error; err != nil {
		return resource{}, false, err
	}
	if saved.PayloadHash != row.PayloadHash || saved.GroupID != row.GroupID {
		return resource{}, false, problem(http.StatusConflict, "idempotency_conflict", "Idempotency-Key was used for a different request")
	}
	return saved, saved.ID == row.ID, nil
}

func finishAsset(db *gorm.DB, channel assetChannel, saved resource, remote remoteAsset) (resource, error) {
	if !channel.backend.validID(saved.Kind, remote.ID) || (saved.Kind == kindImage && !validRemoteImage(remote)) {
		return resource{}, invalidResponse()
	}
	updates := map[string]any{"upstream_id": remote.ID}
	if saved.Kind == kindImage {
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
