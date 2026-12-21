package integrationtests

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multiversx/mx-chain-core-go/data/api"
	"github.com/multiversx/mx-chain-core-go/data/mock"
	"github.com/multiversx/mx-chain-core-go/hashing/keccak"
	crypto "github.com/multiversx/mx-chain-crypto-go"
	"github.com/multiversx/mx-chain-crypto-go/signing"
	"github.com/multiversx/mx-chain-crypto-go/signing/ed25519"
	sdkCore "github.com/multiversx/mx-sdk-go/core"
	sdkData "github.com/multiversx/mx-sdk-go/data"
	sdkTestsCommon "github.com/multiversx/mx-sdk-go/testsCommon"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/multiversx/mx-multi-factor-auth-go-service/config"
	"github.com/multiversx/mx-multi-factor-auth-go-service/core"
	"github.com/multiversx/mx-multi-factor-auth-go-service/core/requests"
	"github.com/multiversx/mx-multi-factor-auth-go-service/handlers"
	storageFactory "github.com/multiversx/mx-multi-factor-auth-go-service/handlers/storage/factory"
	"github.com/multiversx/mx-multi-factor-auth-go-service/metrics"
	"github.com/multiversx/mx-multi-factor-auth-go-service/resolver"
	"github.com/multiversx/mx-multi-factor-auth-go-service/testscommon"
)

const (
	firstGuardianPubKey  = "first public"
	secondGuardianPubKey = "second public"
	registerDelayInSec   = 10
	numInstances         = 3
)

var marshaller = &sdkTestsCommon.MarshalizerMock{}

// registrationService is the part of the service resolver used by these tests
type registrationService interface {
	RegisterUser(userAddress sdkCore.AddressHandler, request requests.RegistrationPayload) (*requests.OTP, string, error)
}

type mongoTestEnv struct {
	uri    string
	dbName string
}

func newMongoTestEnv(t *testing.T) *mongoTestEnv {
	uri := os.Getenv(mongoTestURIEnv)
	if uri == "" {
		t.Skipf("%s not set, skipping mongodb integration test", mongoTestURIEnv)
	}

	env := &mongoTestEnv{
		uri:    uri,
		dbName: fmt.Sprintf("mfa_registration_test_%d", time.Now().UnixNano()),
	}
	t.Cleanup(func() {
		client, err := mongo.Connect(context.Background(), options.Client().ApplyURI(uri))
		if err != nil {
			return
		}
		_ = client.Database(env.dbName).Drop(context.Background())
		_ = client.Disconnect(context.Background())
	})

	return env
}

// newStorage builds the storage like the production factory, with its own connection, like a separate instance
func (env *mongoTestEnv) newStorage(t *testing.T, numCollections uint32) core.StorageWithIndex {
	cfg := config.Config{General: config.GeneralConfig{DBType: core.MongoDB}}
	externalCfg := config.ExternalConfig{MongoDB: config.MongoDBConfig{
		URI:                   env.uri,
		DBName:                env.dbName,
		ConnectTimeoutInSec:   5,
		OperationTimeoutInSec: 5,
		NumUsersCollections:   numCollections,
	}}

	db, err := storageFactory.NewStorageWithIndexFactory(cfg, externalCfg, metrics.NewStatusMetrics()).Create()
	require.Nil(t, err)
	t.Cleanup(func() {
		_ = db.Close()
	})

	return db
}

func createPrivateKeyStub(pubKey string) crypto.PrivateKey {
	return &sdkTestsCommon.PrivateKeyStub{
		ToByteArrayCalled: func() ([]byte, error) {
			return []byte(pubKey + " private"), nil
		},
		GeneratePublicCalled: func() crypto.PublicKey {
			return &sdkTestsCommon.PublicKeyStub{
				ToByteArrayCalled: func() ([]byte, error) {
					return []byte(pubKey), nil
				},
			}
		},
	}
}

func createTOTPHandler(counter *uint32) handlers.TOTPHandler {
	return &testscommon.TOTPHandlerStub{
		CreateTOTPCalled: func(account string) (handlers.OTP, error) {
			secret := fmt.Sprintf("SECRET%d", atomic.AddUint32(counter, 1))
			return &testscommon.TotpStub{
				UrlCalled: func() (string, error) {
					return "otpauth://totp/MultiversX:erd1?algorithm=SHA1&counter=0&digits=6&issuer=MultiversX&period=30&secret=" + secret, nil
				},
				ToBytesCalled: func() ([]byte, error) {
					return []byte(secret), nil
				},
			}, nil
		},
		TOTPFromBytesCalled: func(encryptedMessage []byte) (handlers.OTP, error) {
			return &testscommon.TotpStub{}, nil
		},
	}
}

func createResolverArgs(db core.StorageWithIndex, totpCounter *uint32, activeGuardian string) resolver.ArgServiceResolver {
	keyGen := signing.NewKeyGenerator(ed25519.NewEd25519())
	return resolver.ArgServiceResolver{
		UserEncryptor: &testscommon.UserEncryptorStub{
			EncryptUserInfoCalled: func(user *core.UserInfo) (*core.UserInfo, error) {
				userCopy := *user
				return &userCopy, nil
			},
			DecryptUserInfoCalled: func(user *core.UserInfo) (*core.UserInfo, error) {
				userCopy := *user
				return &userCopy, nil
			},
		},
		TOTPHandler: createTOTPHandler(totpCounter),
		SecureOtpHandler: &testscommon.SecureOtpHandlerStub{
			IsVerificationAllowedAndIncreaseTrialsCalled: func(account string, ip string) (*requests.OTPCodeVerifyData, error) {
				return &requests.OTPCodeVerifyData{}, nil
			},
		},
		HttpClientWrapper: &testscommon.HttpClientWrapperStub{
			GetGuardianDataCalled: func(ctx context.Context, address string) (*api.GuardianData, error) {
				return &api.GuardianData{ActiveGuardian: &api.Guardian{Address: activeGuardian}}, nil
			},
			GetAccountCalled: func(ctx context.Context, address string) (*sdkData.Account, error) {
				return &sdkData.Account{Balance: "1"}, nil
			},
		},
		KeysGenerator: &testscommon.KeysGeneratorStub{
			GenerateKeysCalled: func(index uint32) ([]crypto.PrivateKey, error) {
				return []crypto.PrivateKey{createPrivateKeyStub(firstGuardianPubKey), createPrivateKeyStub(secondGuardianPubKey)}, nil
			},
		},
		PubKeyConverter: &mock.PubkeyConverterStub{
			DecodeCalled: func(humanReadable string) ([]byte, error) {
				return []byte(humanReadable), nil
			},
			EncodeCalled: func(pkBytes []byte) (string, error) {
				return string(pkBytes), nil
			},
		},
		RegisteredUsersDB:             db,
		UserDataMarshaller:            marshaller,
		TxMarshaller:                  marshaller,
		TxHasher:                      keccak.NewKeccak(),
		SignatureVerifier:             &sdkTestsCommon.SignerStub{},
		GuardedTxBuilder:              &testscommon.GuardedTxBuilderStub{},
		KeyGen:                        keyGen,
		CryptoComponentsHolderFactory: &testscommon.CryptoComponentsHolderFactoryStub{},
		Config: config.ServiceResolverConfig{
			RequestTimeInSeconds:             1,
			MaxTransactionsAllowedForSigning: 10,
			DelayBetweenOTPWritesInSec:       registerDelayInSec,
		},
	}
}

func createInstances(t *testing.T, env *mongoTestEnv, numCollections uint32, activeGuardian string) []registrationService {
	counter := uint32(0)
	instances := make([]registrationService, 0, numInstances)
	for i := 0; i < numInstances; i++ {
		instance, err := resolver.NewServiceResolver(createResolverArgs(env.newStorage(t, numCollections), &counter, activeGuardian))
		require.Nil(t, err)
		instances = append(instances, instance)
	}

	return instances
}

// an already registered user whose first guardian waits for verify-code, with otps old enough to be changed
func pendingFirstGuardianUser() core.UserInfo {
	oldTimestamp := time.Now().Unix() - 10*registerDelayInSec
	return core.UserInfo{
		Index: 2,
		FirstGuardian: core.GuardianInfo{
			PublicKey:  []byte(firstGuardianPubKey),
			PrivateKey: []byte(firstGuardianPubKey + " private"),
			State:      core.NotUsable,
			OTPData:    core.OTPInfo{OTP: []byte("first otp"), LastTOTPChangeTimestamp: oldTimestamp},
		},
		SecondGuardian: core.GuardianInfo{
			PublicKey:  []byte(secondGuardianPubKey),
			PrivateKey: []byte(secondGuardianPubKey + " private"),
			State:      core.Usable,
			OTPData:    core.OTPInfo{OTP: []byte("second otp"), LastTOTPChangeTimestamp: oldTimestamp},
		},
	}
}

func marshalUser(t *testing.T, userInfo core.UserInfo) []byte {
	buff, err := marshaller.Marshal(&userInfo)
	require.Nil(t, err)
	return buff
}

func readUser(t *testing.T, db core.StorageWithIndex, userAddress []byte) (core.UserInfo, int64) {
	buff, version, err := db.GetWithVersion(userAddress)
	require.Nil(t, err)
	userInfo := core.UserInfo{}
	require.Nil(t, marshaller.Unmarshal(&userInfo, buff))
	return userInfo, version
}

func newRandomAddress(t *testing.T) sdkCore.AddressHandler {
	pubKey := make([]byte, 32)
	_, err := rand.Read(pubKey)
	require.Nil(t, err)
	return sdkData.NewAddressFromBytes(pubKey)
}

type registrationResults struct {
	successes []*requests.OTP
	tooEarly  int
	conflicts int
	others    []error
}

func registerConcurrently(instances []registrationService, userAddress sdkCore.AddressHandler, numRequests int) registrationResults {
	var mut sync.Mutex
	results := registrationResults{}
	var wg sync.WaitGroup
	wg.Add(numRequests)
	for i := 0; i < numRequests; i++ {
		go func(idx int) {
			defer wg.Done()
			otpInfo, _, err := instances[idx%len(instances)].RegisterUser(userAddress, requests.RegistrationPayload{})

			mut.Lock()
			defer mut.Unlock()
			switch {
			case err == nil:
				results.successes = append(results.successes, otpInfo)
			case errors.Is(err, handlers.ErrRegistrationFailed):
				results.tooEarly++
			case errors.Is(err, resolver.ErrConcurrentUpdate):
				results.conflicts++
			default:
				results.others = append(results.others, err)
			}
		}(i)
	}
	wg.Wait()

	return results
}

func TestConcurrentRegistration_NewUserFromMultipleInstances(t *testing.T) {
	env := newMongoTestEnv(t)
	instances := createInstances(t, env, 2, "")
	userAddress := newRandomAddress(t)

	numRequests := 30
	results := registerConcurrently(instances, userAddress, numRequests)
	require.Empty(t, results.others)
	require.Len(t, results.successes, 1)
	assert.Equal(t, numRequests-1, results.tooEarly+results.conflicts)

	stored, version := readUser(t, env.newStorage(t, 2), userAddress.AddressBytes())
	assert.Equal(t, int64(1), version)
	assert.Equal(t, results.successes[0].Secret, string(stored.FirstGuardian.OTPData.OTP))
	assert.Equal(t, []byte(firstGuardianPubKey), stored.FirstGuardian.PublicKey)
}

func TestConcurrentRegistration_ExistingUserFromMultipleInstances(t *testing.T) {
	env := newMongoTestEnv(t)
	instances := createInstances(t, env, 2, secondGuardianPubKey)
	db := env.newStorage(t, 2)
	userAddress := newRandomAddress(t)
	require.Nil(t, db.Insert(userAddress.AddressBytes(), marshalUser(t, pendingFirstGuardianUser())))

	numRequests := 30
	results := registerConcurrently(instances, userAddress, numRequests)
	require.Empty(t, results.others)
	require.Len(t, results.successes, 1)
	assert.Equal(t, numRequests-1, results.tooEarly+results.conflicts)

	stored, version := readUser(t, db, userAddress.AddressBytes())
	assert.Equal(t, int64(2), version)
	assert.Equal(t, results.successes[0].Secret, string(stored.FirstGuardian.OTPData.OTP))
	assert.Equal(t, core.NotUsable, stored.FirstGuardian.State)
	assert.Equal(t, pendingFirstGuardianUser().SecondGuardian, stored.SecondGuardian)
}

func TestConcurrentRegistration_LegacyUserWithoutVersion(t *testing.T) {
	env := newMongoTestEnv(t)
	instances := createInstances(t, env, 1, secondGuardianPubKey)
	userAddress := newRandomAddress(t)

	// written by the previous binary, without a version field
	client, err := mongo.Connect(context.Background(), options.Client().ApplyURI(env.uri))
	require.Nil(t, err)
	defer func() {
		_ = client.Disconnect(context.Background())
	}()
	coll := client.Database(env.dbName).Collection("users_0")
	_, err = coll.InsertOne(context.Background(), bson.D{
		{Key: "_id", Value: string(userAddress.AddressBytes())},
		{Key: "value", Value: marshalUser(t, pendingFirstGuardianUser())},
	})
	require.Nil(t, err)

	results := registerConcurrently(instances, userAddress, 10)
	require.Empty(t, results.others)
	require.Len(t, results.successes, 1)

	stored, version := readUser(t, env.newStorage(t, 1), userAddress.AddressBytes())
	assert.Equal(t, int64(1), version)
	assert.Equal(t, results.successes[0].Secret, string(stored.FirstGuardian.OTPData.OTP))

	raw := bson.M{}
	require.Nil(t, coll.FindOne(context.Background(), bson.D{{Key: "_id", Value: string(userAddress.AddressBytes())}}).Decode(&raw))
	assert.Equal(t, int64(1), raw["version"])
}
