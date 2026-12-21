package bucket

import (
	"errors"
	"sync"
	"testing"

	"github.com/multiversx/mx-multi-factor-auth-go-service/core"
	"github.com/multiversx/mx-multi-factor-auth-go-service/handlers/storage"
	"github.com/multiversx/mx-multi-factor-auth-go-service/mongodb"
	"github.com/multiversx/mx-multi-factor-auth-go-service/testscommon"
	"github.com/stretchr/testify/assert"
)

func TestNewMongoDBIndexHandler(t *testing.T) {
	t.Parallel()

	t.Run("nil mongo client should error", func(t *testing.T) {
		t.Parallel()

		handler, err := NewMongoDBIndexHandler(nil, "collName")
		assert.Equal(t, core.ErrNilMongoDBClient, err)
		assert.Nil(t, handler)
	})

	t.Run("empty collection name string, should error", func(t *testing.T) {
		t.Parallel()

		handler, err := NewMongoDBIndexHandler(&testscommon.MongoDBClientStub{}, "")
		assert.True(t, errors.Is(err, core.ErrInvalidValue))
		assert.Nil(t, handler)
	})

	t.Run("empty bucket and put lastIndexKey fails", func(t *testing.T) {
		t.Parallel()

		handler, err := NewMongoDBIndexHandler(&testscommon.MongoDBClientStub{
			PutIndexIfNotExistsCalled: func(collID mongodb.CollectionID, key []byte, index uint32) error {
				return errExpected
			},
		}, "collName")
		assert.Equal(t, errExpected, err)
		assert.Nil(t, handler)
	})

	t.Run("should work, empty bucket", func(t *testing.T) {
		t.Parallel()

		handler, err := NewMongoDBIndexHandler(&testscommon.MongoDBClientStub{}, "collName")
		assert.Nil(t, err)
		assert.NotNil(t, handler)
	})
}

func TestMongodbIndexHandler_IsInterfaceNil(t *testing.T) {
	t.Parallel()

	var mid *mongodbIndexHandler
	assert.True(t, mid.IsInterfaceNil())

	mid, _ = NewMongoDBIndexHandler(&testscommon.MongoDBClientStub{}, "collName")
	assert.False(t, mid.IsInterfaceNil())
}

func TestMongoDBIndexHandler_Operations(t *testing.T) {
	t.Parallel()

	defer func() {
		r := recover()
		if r != nil {
			assert.Fail(t, "should have not panicked")
		}
	}()

	handler, _ := NewMongoDBIndexHandler(&testscommon.MongoDBClientStub{
		IncrementIndexCalled: func(collID mongodb.CollectionID, key []byte) (uint32, error) {
			return 1, nil
		},
	}, "collName")

	numCalls := 10000
	var wg sync.WaitGroup
	wg.Add(numCalls)
	for i := 0; i < numCalls; i++ {
		go func(idx int) {
			switch idx % 6 {
			case 0:
				_, err := handler.AllocateBucketIndex()
				assert.Nil(t, err)
			case 1:
				assert.Nil(t, handler.PutIfVersion([]byte("key"), []byte("data"), 0))
			case 2:
				_, err := handler.Get([]byte("key"))
				assert.Nil(t, err)
			case 3:
				assert.Nil(t, handler.Has([]byte("key")))
			case 4:
				assert.Nil(t, handler.Close())
			case 5:
				_, err := handler.Count()
				assert.Nil(t, err)
			default:
				assert.Fail(t, "should not hit default")
			}
			wg.Done()
		}(i)
	}
	wg.Wait()
}

func TestMongoDBIndexHandler_Count(t *testing.T) {
	t.Parallel()

	providedColl := mongodb.CollectionID("coll")
	wasCalled := false
	client := &testscommon.MongoDBClientStub{
		CountEntriesCalled: func(collID mongodb.CollectionID, excludedKey []byte) (uint32, error) {
			wasCalled = true
			assert.Equal(t, providedColl, collID)
			assert.Equal(t, []byte(lastIndexKey), excludedKey)
			return 7, nil
		},
	}
	handler, err := NewMongoDBIndexHandler(client, providedColl)
	assert.Nil(t, err)

	count, err := handler.Count()
	assert.Nil(t, err)
	assert.Equal(t, uint32(7), count)
	assert.True(t, wasCalled)
}

func TestShardedStorageWithIndex_CountIgnoresUnusedIndexes(t *testing.T) {
	t.Parallel()

	client := testscommon.NewMongoDBClientMock(1)
	collID := client.GetAllCollectionsIDs()[0]
	handler, err := NewMongoDBIndexHandler(client, collID)
	assert.Nil(t, err)

	sswi, err := NewShardedStorageWithIndex(ArgShardedStorageWithIndex{
		BucketIDProvider: &testscommon.BucketIDProviderStub{},
		BucketHandlers:   map[uint32]core.IndexHandler{0: handler},
	})
	assert.Nil(t, err)

	// two instances register the same new address
	firstAddr := []byte("first")
	index1, err := sswi.AllocateIndex(firstAddr)
	assert.Nil(t, err)
	index2, err := sswi.AllocateIndex(firstAddr)
	assert.Nil(t, err)
	assert.NotEqual(t, index1, index2)

	assert.Nil(t, sswi.Insert(firstAddr, []byte("data")))
	assert.Equal(t, storage.ErrKeyAlreadyExists, sswi.Insert(firstAddr, []byte("data")))

	count, err := sswi.Count()
	assert.Nil(t, err)
	assert.Equal(t, uint32(1), count)

	secondAddr := []byte("second")
	index3, err := sswi.AllocateIndex(secondAddr)
	assert.Nil(t, err)
	assert.NotContains(t, []uint32{index1, index2}, index3)
	assert.Nil(t, sswi.Insert(secondAddr, []byte("data")))

	count, err = sswi.Count()
	assert.Nil(t, err)
	assert.Equal(t, uint32(2), count)
}
