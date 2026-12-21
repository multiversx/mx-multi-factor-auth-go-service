package integrationtests

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
	"go.mongodb.org/mongo-driver/mongo/writeconcern"

	"github.com/multiversx/mx-multi-factor-auth-go-service/handlers/storage"
	"github.com/multiversx/mx-multi-factor-auth-go-service/mongodb"
	"github.com/multiversx/mx-multi-factor-auth-go-service/testscommon"
)

// set to a replica set uri to run, e.g. mongodb://127.0.0.1:27017/?replicaSet=rs0
const mongoTestURIEnv = "MONGODB_TEST_URI"

type findEventsRecorder struct {
	mut       sync.Mutex
	readPrefs []string
}

func (r *findEventsRecorder) started(_ context.Context, evt *event.CommandStartedEvent) {
	if evt.CommandName != "find" {
		return
	}

	mode := "primary" // omitted means primary
	readPref, err := evt.Command.LookupErr("$readPreference")
	if err == nil {
		mode = readPref.Document().Lookup("mode").StringValue()
	}

	r.mut.Lock()
	r.readPrefs = append(r.readPrefs, mode)
	r.mut.Unlock()
}

func (r *findEventsRecorder) last() string {
	r.mut.Lock()
	defer r.mut.Unlock()
	return r.readPrefs[len(r.readPrefs)-1]
}

func createRealMongoClient(t *testing.T) (mongodb.MongoDBClient, *mongo.Collection, *findEventsRecorder) {
	uri := os.Getenv(mongoTestURIEnv)
	if uri == "" {
		t.Skipf("%s not set, skipping mongodb integration test", mongoTestURIEnv)
	}

	recorder := &findEventsRecorder{}
	// same options as the production factory
	opts := options.Client().ApplyURI(uri).
		SetConnectTimeout(5 * time.Second).
		SetTimeout(5 * time.Second).
		SetWriteConcern(writeconcern.New(writeconcern.WMajority())).
		SetReadPreference(readpref.SecondaryPreferred()).
		SetMonitor(&event.CommandMonitor{Started: recorder.started})

	driverClient, err := mongo.NewClient(opts)
	require.Nil(t, err)

	dbName := fmt.Sprintf("mfa_occ_test_%d", time.Now().UnixNano())
	client, err := mongodb.NewClient(driverClient, dbName, 1, &testscommon.StatusMetricsStub{})
	require.Nil(t, err)

	t.Cleanup(func() {
		_ = driverClient.Database(dbName).Drop(context.Background())
		_ = client.Close()
	})

	collID := client.GetAllCollectionsIDs()[0]
	return client, driverClient.Database(dbName).Collection(string(collID)), recorder
}

func TestMongoDB_VersionedOperationsOnLegacyDocuments(t *testing.T) {
	client, rawColl, _ := createRealMongoClient(t)
	collID := client.GetAllCollectionsIDs()[0]
	key := []byte("legacy user")

	// written by the old code, without version
	_, err := rawColl.InsertOne(context.Background(), bson.D{{Key: "_id", Value: string(key)}, {Key: "value", Value: []byte("old")}})
	require.Nil(t, err)

	data, version, err := client.GetWithVersion(collID, key)
	require.Nil(t, err)
	assert.Equal(t, []byte("old"), data)
	assert.Equal(t, int64(0), version)

	require.Nil(t, client.PutIfVersion(collID, key, []byte("new"), 0))
	assert.Equal(t, storage.ErrVersionMismatch, client.PutIfVersion(collID, key, []byte("stale"), 0))

	// the old read path still works on versioned documents
	data, err = client.Get(collID, key)
	require.Nil(t, err)
	assert.Equal(t, []byte("new"), data)

	// the old binary's $set write keeps the version, so rollback does not corrupt data
	_, err = rawColl.UpdateOne(context.Background(),
		bson.D{{Key: "_id", Value: string(key)}},
		bson.D{{Key: "$set", Value: bson.D{{Key: "value", Value: []byte("old binary write")}}}},
	)
	require.Nil(t, err)
	data, version, err = client.GetWithVersion(collID, key)
	require.Nil(t, err)
	assert.Equal(t, []byte("old binary write"), data)
	assert.Equal(t, int64(1), version)
}

func TestMongoDB_PutIfVersionOnNullVersion(t *testing.T) {
	client, rawColl, _ := createRealMongoClient(t)
	collID := client.GetAllCollectionsIDs()[0]
	key := []byte("null version user")

	_, err := rawColl.InsertOne(context.Background(), bson.D{
		{Key: "_id", Value: string(key)},
		{Key: "value", Value: []byte("old")},
		{Key: "version", Value: nil},
	})
	require.Nil(t, err)

	require.Nil(t, client.PutIfVersion(collID, key, []byte("new"), 0))
	data, version, err := client.GetWithVersion(collID, key)
	require.Nil(t, err)
	assert.Equal(t, []byte("new"), data)
	assert.Equal(t, int64(1), version)
}

func TestMongoDB_InsertAndPutIfVersion(t *testing.T) {
	client, rawColl, _ := createRealMongoClient(t)
	collID := client.GetAllCollectionsIDs()[0]
	key := []byte("user")

	require.Nil(t, client.Insert(collID, key, []byte("first")))
	assert.Equal(t, storage.ErrKeyAlreadyExists, client.Insert(collID, key, []byte("second")))

	data, version, err := client.GetWithVersion(collID, key)
	require.Nil(t, err)
	assert.Equal(t, []byte("first"), data)
	assert.Equal(t, int64(1), version)

	require.Nil(t, client.PutIfVersion(collID, key, []byte("updated"), 1))
	assert.Equal(t, storage.ErrVersionMismatch, client.PutIfVersion(collID, key, []byte("stale"), 1))

	data, version, err = client.GetWithVersion(collID, key)
	require.Nil(t, err)
	assert.Equal(t, []byte("updated"), data)
	assert.Equal(t, int64(2), version)

	// a missing document is never created by a conditional update
	missingKey := []byte("missing")
	assert.Equal(t, storage.ErrVersionMismatch, client.PutIfVersion(collID, missingKey, []byte("data"), 0))
	count, err := rawColl.CountDocuments(context.Background(), bson.D{{Key: "_id", Value: string(missingKey)}})
	require.Nil(t, err)
	assert.Zero(t, count)
}

func TestMongoDB_VersionedOperationsDoNotTouchTheIndex(t *testing.T) {
	client, _, _ := createRealMongoClient(t)
	collID := client.GetAllCollectionsIDs()[0]
	indexKey := []byte("lastAllocatedIndex")

	require.Nil(t, client.PutIndexIfNotExists(collID, indexKey, 0))
	_, err := client.IncrementIndex(collID, indexKey)
	require.Nil(t, err)

	require.Nil(t, client.Insert(collID, []byte("user"), []byte("data")))
	require.Nil(t, client.PutIfVersion(collID, []byte("user"), []byte("data2"), 1))

	index, err := client.GetIndex(collID, indexKey)
	require.Nil(t, err)
	assert.Equal(t, uint32(1), index)
}

func TestMongoDB_GetWithVersionReadsFromPrimary(t *testing.T) {
	client, _, recorder := createRealMongoClient(t)
	collID := client.GetAllCollectionsIDs()[0]
	require.Nil(t, client.Insert(collID, []byte("user"), []byte("data")))

	_, err := client.Get(collID, []byte("user"))
	require.Nil(t, err)
	assert.Equal(t, "secondaryPreferred", recorder.last())

	_, _, err = client.GetWithVersion(collID, []byte("user"))
	require.Nil(t, err)
	assert.Equal(t, "primary", recorder.last())
}

func TestMongoDB_ConcurrentReadModifyWriteShouldNotLoseUpdates(t *testing.T) {
	client, _, _ := createRealMongoClient(t)
	collID := client.GetAllCollectionsIDs()[0]
	key := []byte("counter")
	require.Nil(t, client.Insert(collID, key, make([]byte, 8)))

	numWriters := 20
	maxAttemptsPerWriter := 200
	var wg sync.WaitGroup
	wg.Add(numWriters)
	errs := make(chan error, numWriters)
	for i := 0; i < numWriters; i++ {
		go func() {
			defer wg.Done()
			for attempt := 0; attempt < maxAttemptsPerWriter; attempt++ {
				data, version, err := client.GetWithVersion(collID, key)
				if err != nil {
					errs <- err
					return
				}

				newData := make([]byte, 8)
				binary.BigEndian.PutUint64(newData, binary.BigEndian.Uint64(data)+1)
				err = client.PutIfVersion(collID, key, newData, version)
				if errors.Is(err, storage.ErrVersionMismatch) {
					continue
				}
				errs <- err
				return
			}
			errs <- errors.New("too many attempts")
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.Nil(t, err)
	}

	data, version, err := client.GetWithVersion(collID, key)
	require.Nil(t, err)
	assert.Equal(t, uint64(numWriters), binary.BigEndian.Uint64(data))
	assert.Equal(t, int64(numWriters+1), version)
}
