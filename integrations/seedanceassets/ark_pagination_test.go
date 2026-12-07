package seedanceassets

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestArkRelayPaginationIsolation(t *testing.T) {
	var driver gorm.Dialector = sqlite.Open(":memory:")
	if dsn := os.Getenv("MODELSPAN_TEST_MYSQL_DSN"); dsn != "" {
		driver = mysql.Open(dsn)
	}
	if dsn := os.Getenv("MODELSPAN_TEST_POSTGRES_DSN"); dsn != "" {
		driver = postgres.Open(dsn)
	}
	db, err := gorm.Open(driver, &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.NoError(t, db.AutoMigrate(&resource{}))
	a := arkLibrary{mode: "relay"}
	random := common.GetUUID()[:7]
	account := digest(random)
	ch := assetChannel{id: 9921, provider: providerTokenStack, accountHash: account, backend: tokenStackClient{baseURL: "https://corp.tokenstack.cc", key: random}}
	owner := 34892
	sequence := 0
	create := func(user int, project, kind, parent string) resource {
		sequence++
		prefix := "asset"
		if kind == "ark_group" {
			prefix = "group"
		}
		id := fmt.Sprintf("%s-20261207123456-%s%d", prefix, random, sequence)
		r := resource{ID: common.GetUUID(), OwnerID: user, PublicProject: project, Provider: ch.provider, ChannelID: ch.id,
			AccountHash: ch.accountHash, ArkAccount: a.account(), Kind: kind, GroupID: parent, NativeID: &id, RequestKey: common.GetUUID()}
		require.NoError(t, db.Create(&r).Error)
		return r
	}
	myGroup := create(owner, "Ops", "ark_group", "")
	otherProject := create(owner, "ops", "ark_group", "")
	foreign := create(owner+1, "Ops", "ark_group", "")
	one := create(owner, "Ops", "ark_image", myGroup.ID)
	two := create(owner, "Ops", "ark_image", myGroup.ID)
	processing := create(owner, "Ops", "ark_image", myGroup.ID)
	wrongGroup := create(owner, "ops", "ark_image", otherProject.ID)
	other := create(owner+1, "Ops", "ark_image", foreign.ID)

	myItem := func(r, group resource, status string) arkItem {
		return arkItem{ID: *r.NativeID, GroupID: *group.NativeID, AssetType: "Image", Status: status}
	}
	// Upstream disregards its filters, repeats a row across pages, and includes
	// an unknown asset under a real group. A customer must see only owned assets.
	samples := make([]arkItem, 96)
	for i := range samples {
		samples[i] = arkItem{ID: fmt.Sprintf("asset-20261207123456-unknown%d", i), GroupID: *myGroup.NativeID, AssetType: "Image", Status: "Active"}
	}
	samples = append(samples, myItem(one, myGroup, "Active"), myItem(wrongGroup, myGroup, "Active"), myItem(other, foreign, "Active"), myItem(processing, myGroup, "Processing"), myItem(one, myGroup, "Active"), myItem(two, myGroup, "Active"))
	calls := 0
	a.client = &http.Client{Transport: assetRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		var body struct{ PageNumber, PageSize int }
		require.NoError(t, common.DecodeJson(r.Body, &body))
		require.Equal(t, 100, body.PageSize)
		values := samples
		if r.URL.Query().Get("Action") == "ListAssetGroups" {
			values = []arkItem{{ID: *foreign.NativeID}, {ID: *otherProject.NativeID}, {ID: *myGroup.NativeID}}
		}
		start := min((body.PageNumber-1)*body.PageSize, len(values))
		stop := min(start+body.PageSize, len(values))
		encoded, err := common.Marshal(map[string]any{"Result": map[string]any{"Items": values[start:stop], "TotalCount": len(values)}})
		require.NoError(t, err)
		w := httptest.NewRecorder()
		_, err = w.Write(encoded)
		require.NoError(t, err)
		return w.Result(), nil
	})}
	list := func(user int, project, action string, params gin.H) (gin.H, error) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/", nil)
		f := map[string]any{"GroupType": "AIGC"}
		if action == "ListAssets" {
			f["Statuses"] = []any{"Active"}
		}
		params["Filter"] = f
		out, err := a.list(c, db, user, ch, action, project, params)
		if err != nil {
			return nil, err
		}
		return out.(gin.H), nil
	}
	numbered := func() gin.H { return gin.H{"PageNumber": float64(2), "PageSize": float64(1)} }
	result, err := list(owner, "Ops", "ListAssets", numbered())
	require.NoError(t, err)
	assert.Equal(t, 2, result["TotalCount"])
	items := result["Items"].([]arkItem)
	require.Len(t, items, 1)
	assert.Equal(t, *two.NativeID, items[0].ID)
	result, err = list(owner, "Ops", "ListAssetGroups", gin.H{"PageNumber": float64(1), "PageSize": float64(5)})
	require.NoError(t, err)
	assert.Equal(t, 1, result["TotalCount"])
	assert.Equal(t, *myGroup.NativeID, result["Items"].([]arkItem)[0].ID)
	result, err = list(owner, "Ops", "ListAssets", gin.H{"MaxResults": float64(1)})
	require.NoError(t, err)
	assert.NotContains(t, result, "TotalCount")
	id := result["NextToken"].(string)
	assert.Equal(t, *one.NativeID, result["Items"].([]arkItem)[0].ID)
	result, err = list(owner, "Ops", "ListAssets", gin.H{"MaxResults": float64(1), "NextToken": id})
	require.NoError(t, err)
	assert.Equal(t, *two.NativeID, result["Items"].([]arkItem)[0].ID)
	assert.NotContains(t, result, "NextToken")
	before := calls
	for _, tc := range []struct {
		user                    int
		project, action, cursor string
	}{
		{owner + 1, "Ops", "ListAssets", id}, {owner, "ops", "ListAssets", id}, {owner, "empty", "ListAssets", id}, {owner, "Ops", "ListAssetGroups", id},
		{owner, "Ops", "ListAssets", id + "x"},
	} {
		_, err := list(tc.user, tc.project, tc.action, gin.H{"NextToken": tc.cursor})
		require.Error(t, err)
	}
	assert.Equal(t, before, calls)
}
