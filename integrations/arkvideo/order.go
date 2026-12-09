// Package arkvideo presents metered Seedance tasks through the Ark video API.
package arkvideo

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const Path = "/api/v3/contents/generations/tasks"
const pluginKey = "seedance-metered"

var officialTaskID = regexp.MustCompile(`^cgt-[0-9]{14}-[A-Za-z0-9]{1,32}$`)
var errKeyConflict = errors.New("idempotency key belongs to another request")

// The reservation is committed before the first upstream attempt. Losing the
// HTTP connection, or a restart between submission and polling, cannot turn a
// replay of the reservation into another charge.
type order struct {
	TaskID           string  `gorm:"size:64;primaryKey"`
	OwnerID          int     `gorm:"not null;index:idx_ark_video_owner"`
	OfficialID       *string `gorm:"size:64;uniqueIndex"`
	RequestKey       string  `gorm:"size:64;not null;uniqueIndex"`
	PayloadHash      string  `gorm:"size:64;not null"`
	AutoKey          string  `gorm:"size:40"`
	PendingHash      *string `gorm:"size:64;uniqueIndex"`
	HiddenAt         *time.Time
	CancelAcceptedAt *time.Time
	FailureStatus    int
	CallbackURL      string `gorm:"type:text"`
	CallbackFormat   string `gorm:"size:20"`
	CallbackState    string `gorm:"size:20"`
	CallbackPending  string `gorm:"size:20"`
	CallbackPayload  []byte
	CallbackAttempts int
	CallbackNextAt   int64 `gorm:"index"`
	CreatedAt        time.Time
}

func (order) TableName() string { return "modelspan_ark_video_orders" }

func Start() error {
	if model.DB == nil || !common.IsMasterNode {
		return nil
	}
	if err := Migrate(model.DB); err != nil {
		return err
	}
	startCallbackWorker()
	return nil
}

// Migrate installs the order ledger without starting background delivery.
func Migrate(db *gorm.DB) error { return db.AutoMigrate(&order{}) }

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// An omitted key coalesces copies of the pending request only. Independent,
// identical successful requests stay billable as in Ark. Clients requiring
// replay after loss of a successful response must supply a stable explicit key.
func reserveOrder(db *gorm.DB, row order, key string) (order, bool, error) {
	row.TaskID = model.GenerateTaskID()
	if row.CallbackURL == "" {
		row.CallbackNextAt = -1
	}
	if key == "" {
		row.AutoKey = uuid.NewString()
		key = row.AutoKey
		pending := digest(fmt.Sprintf("%d:%s:pending:%s", row.OwnerID, row.CallbackFormat, row.PayloadHash))
		row.PendingHash = &pending

	}
	row.RequestKey = digest(fmt.Sprintf("%d:%s:key:%s", row.OwnerID, row.CallbackFormat, key))
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
		return order{}, false, err
	}
	var found order
	q := db.Where("owner_id = ?", row.OwnerID)
	if row.PendingHash == nil {
		q = q.Where("request_key = ?", row.RequestKey)
	} else {
		q = q.Where("(request_key = ? OR pending_hash = ?)", row.RequestKey, *row.PendingHash)
	}
	if err := q.Take(&found).Error; err != nil {
		return order{}, false, err
	}
	if found.PayloadHash != row.PayloadHash {
		return order{}, false, errKeyConflict
	}
	return found, row.TaskID == found.TaskID, nil
}

func syncOrder(db *gorm.DB, o *order) (*model.Task, error) {
	var task model.Task
	err := db.Where("task_id = ? AND user_id = ? AND platform = ?", o.TaskID, o.OwnerID, pluginKey).Take(&task).Error
	if err != nil {
		return nil, err
	}
	id := OfficialTaskID(&task)
	if o.OfficialID != nil {
		if id != "" && *o.OfficialID != id {
			return nil, errors.New("official task identifier changed")
		}
		return &task, nil
	}
	if id == "" {
		return &task, nil
	}
	return &task, bindOfficialID(db, o, id)
}

func bindOfficialID(db *gorm.DB, o *order, id string) error {
	if !officialTaskID.MatchString(id) {
		return errors.New("invalid official task identifier")
	}
	res := db.Model(&order{}).Where("task_id = ? AND owner_id = ? AND official_id IS NULL", o.TaskID, o.OwnerID).Update("official_id", id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		var saved order
		if err := db.Where("task_id = ? AND owner_id = ?", o.TaskID, o.OwnerID).Take(&saved).Error; err != nil {
			return err
		}
		if saved.OfficialID == nil || *saved.OfficialID != id {
			return errors.New("conflicting official task identifier")
		}
	}
	o.OfficialID = &id
	return nil
}

var versionedModel = regexp.MustCompile(`^doubao-(seedance-[a-z0-9-]+)-[0-9]{6}$`)

func IsOfficialModel(name string) bool {
	return strings.HasPrefix(name, "doubao-") && ModelFamily(name) != ""
}

// ModelFamily selects the protocol capabilities only. Channel routing and
// pricing always use the model ID requested by the customer.
func ModelFamily(name string) string {
	if strings.HasPrefix(name, "doubao-") {
		match := versionedModel.FindStringSubmatch(name)
		if match == nil {
			return ""
		}
		name = match[1]
	}
	switch name {
	case "seedance-2-0", "seedance-2-0-fast", "seedance-2-0-mini", "seedance-2-5", "seedance-2-5-flash":
		return name
	}
	return ""
}

// A channel may map a public model to the provider's deployment ID. A named
// Seedance target must still represent the same variant as the public model.
func compatibleModelTarget(public, target string) bool {
	folded := strings.ToLower(target)
	if strings.HasPrefix(folded, "doubao-seedance-") || strings.HasPrefix(folded, "seedance-") {
		return ModelFamily(target) == ModelFamily(public)
	}
	return true
}

func validKey(key string) bool {
	return len(key) <= 128 && strings.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) == -1
}

// OfficialTaskID returns only an Ark-issued identifier from the task receipt.
func OfficialTaskID(task *model.Task) string {
	var fields struct {
		Volc string `json:"volc_task_id"`
		ID   string `json:"id"`
	}
	_ = common.Unmarshal(task.Data, &fields)
	for _, id := range []string{fields.Volc, fields.ID, task.PrivateData.UpstreamTaskID} {
		if officialTaskID.MatchString(id) {
			return id
		}
	}
	return ""
}

// LocalTaskID resolves an official ID within the authenticated owner's orders.
// Callers still apply their own token or model restrictions to the task.
func LocalTaskID(db *gorm.DB, owner int, id string) (string, error) {
	if !officialTaskID.MatchString(id) {
		return "", gorm.ErrRecordNotFound
	}
	var o order
	err := db.Select("task_id", "official_id").Where("owner_id = ? AND official_id = ?", owner, id).Take(&o).Error
	if err == nil && (o.OfficialID == nil || *o.OfficialID != id) {
		return "", gorm.ErrRecordNotFound
	}
	return o.TaskID, err
}
