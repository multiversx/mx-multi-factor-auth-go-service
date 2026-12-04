package resolver

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/multiversx/mx-chain-core-go/data/api"
	sdkData "github.com/multiversx/mx-sdk-go/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/multiversx/mx-multi-factor-auth-go-service/core"
	"github.com/multiversx/mx-multi-factor-auth-go-service/core/requests"
	"github.com/multiversx/mx-multi-factor-auth-go-service/handlers"
	"github.com/multiversx/mx-multi-factor-auth-go-service/handlers/storage"
	"github.com/multiversx/mx-multi-factor-auth-go-service/testscommon"
)

func marshalUserForTest(t *testing.T, args ArgServiceResolver, userInfo core.UserInfo) []byte {
	encryptedUser, err := args.UserEncryptor.EncryptUserInfo(&userInfo)
	require.Nil(t, err)
	buff, err := args.UserDataMarshaller.Marshal(encryptedUser)
	require.Nil(t, err)
	return buff
}

func unmarshalUserForTest(t *testing.T, args ArgServiceResolver, data []byte) core.UserInfo {
	userInfo := &core.UserInfo{}
	require.Nil(t, args.UserDataMarshaller.Unmarshal(userInfo, data))
	decrypted, err := args.UserEncryptor.DecryptUserInfo(userInfo)
	require.Nil(t, err)
	return *decrypted
}

// a user whose first guardian was just registered and is waiting for verify-code
func pendingFirstGuardianUser(otp []byte) core.UserInfo {
	userInfo := *providedUserInfo
	userInfo.FirstGuardian.State = core.NotUsable
	userInfo.FirstGuardian.OTPData = core.OTPInfo{
		OTP:                     otp,
		LastTOTPChangeTimestamp: providedUserInfo.FirstGuardian.OTPData.LastTOTPChangeTimestamp,
	}
	return userInfo
}

func createUniqueTOTPHandler(counter *uint32) *testscommon.TOTPHandlerStub {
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
	}
}

func TestServiceResolver_registerUserConcurrentUpdates(t *testing.T) {
	t.Parallel()

	userAddress, _ := sdkData.NewAddressFromBech32String(usrAddr)
	otp := &testscommon.TotpStub{
		ToBytesCalled: func() ([]byte, error) {
			return []byte("new otp"), nil
		},
	}

	t.Run("insert conflict should re-read and follow the registered user path", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		args.Config.DelayBetweenOTPWritesInSec = 10
		concurrentUser := *providedUserInfo
		concurrentUser.FirstGuardian.State = core.NotUsable
		concurrentUser.FirstGuardian.OTPData.LastTOTPChangeTimestamp = time.Now().Unix()

		numGets, numInserts := 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == 1 {
					return nil, 0, storage.ErrKeyNotFound
				}
				return marshalUserForTest(t, args, concurrentUser), 1, nil
			},
			InsertCalled: func(key, data []byte) error {
				numInserts++
				return storage.ErrKeyAlreadyExists
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				assert.Fail(t, "should not write, registration too early")
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		assert.True(t, errors.Is(err, handlers.ErrRegistrationFailed))
		assert.Nil(t, guardian)
		assert.Equal(t, 2, numGets)
		assert.Equal(t, 1, numInserts)
	})
	t.Run("insert other error should be returned without retry", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets := 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				return nil, 0, storage.ErrKeyNotFound
			},
			InsertCalled: func(key, data []byte) error {
				return errExpected
			},
		}

		resolver, _ := NewServiceResolver(args)
		_, _, err := resolver.registerUser(userAddress, otp)
		assert.Equal(t, errExpected, err)
		assert.Equal(t, 1, numGets)
	})
	t.Run("repeated version mismatch should stop with ErrConcurrentUpdate", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numPuts := 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				userInfo := *providedUserInfo
				return marshalUserForTest(t, args, userInfo), 1, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		assert.Equal(t, ErrConcurrentUpdate, err)
		assert.Nil(t, guardian)
		assert.Equal(t, maxConcurrentUpdateAttempts, numPuts)
	})
	t.Run("other write error should be returned without retry", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numPuts := 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				userInfo := *providedUserInfo
				return marshalUserForTest(t, args, userInfo), 1, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return errExpected
			},
		}

		resolver, _ := NewServiceResolver(args)
		_, _, err := resolver.registerUser(userAddress, otp)
		assert.Equal(t, errExpected, err)
		assert.Equal(t, 1, numPuts)
	})
	t.Run("repeated insert conflicts should stop with ErrConcurrentUpdate", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets, numInserts, numAllocs := 0, 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				return nil, 0, storage.ErrKeyNotFound
			},
			AllocateIndexCalled: func(address []byte) (uint32, error) {
				numAllocs++
				return uint32(numAllocs), nil
			},
			InsertCalled: func(key, data []byte) error {
				numInserts++
				return storage.ErrKeyAlreadyExists
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				assert.Fail(t, "should not update a user that was never read")
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		otpInfo, guardian, err := resolver.RegisterUser(userAddress, requests.RegistrationPayload{})
		assert.Equal(t, ErrConcurrentUpdate, err)
		assert.Equal(t, &requests.OTP{TimeSinceGeneration: zeroQRAge}, otpInfo)
		assert.Empty(t, guardian)
		assert.Equal(t, maxConcurrentUpdateAttempts, numGets)
		assert.Equal(t, maxConcurrentUpdateAttempts, numAllocs)
		assert.Equal(t, maxConcurrentUpdateAttempts, numInserts)
	})
	t.Run("insert conflict should update the concurrently created user", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		counter := uint32(0)
		args.TOTPHandler = createUniqueTOTPHandler(&counter)
		numGets := 0
		var savedData []byte
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == 1 {
					return nil, 0, storage.ErrKeyNotFound
				}
				return marshalUserForTest(t, args, *providedUserInfo), 5, nil
			},
			InsertCalled: func(key, data []byte) error {
				return storage.ErrKeyAlreadyExists
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				assert.Equal(t, int64(5), expectedVersion)
				savedData = data
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		otpInfo, guardian, err := resolver.RegisterUser(userAddress, requests.RegistrationPayload{})
		require.Nil(t, err)
		assert.Equal(t, string(providedUserInfo.FirstGuardian.PublicKey), guardian)
		assert.Equal(t, 2, numGets)

		savedUser := unmarshalUserForTest(t, args, savedData)
		assert.Equal(t, providedUserInfo.Index, savedUser.Index)
		assert.Equal(t, otpInfo.Secret, string(savedUser.FirstGuardian.OTPData.OTP))
		assert.Equal(t, providedUserInfo.SecondGuardian.OTPData, savedUser.SecondGuardian.OTPData)
	})
	t.Run("version mismatch should retry on the re-read state, not the stale one", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		staleUser := *providedUserInfo
		staleUser.FirstGuardian.State = core.NotUsable
		freshUser := *providedUserInfo
		freshUser.SecondGuardian.State = core.NotUsable

		numGets := 0
		versions := make([]int64, 0)
		var savedData []byte
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == 1 {
					return marshalUserForTest(t, args, staleUser), 1, nil
				}
				return marshalUserForTest(t, args, freshUser), 2, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				versions = append(versions, expectedVersion)
				if len(versions) == 1 {
					return storage.ErrVersionMismatch
				}
				savedData = data
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		require.Nil(t, err)
		assert.Equal(t, providedUserInfo.SecondGuardian.PublicKey, guardian)
		assert.Equal(t, []int64{1, 2}, versions)

		savedUser := unmarshalUserForTest(t, args, savedData)
		assert.Equal(t, core.Usable, savedUser.FirstGuardian.State)
		assert.Equal(t, providedUserInfo.FirstGuardian.OTPData, savedUser.FirstGuardian.OTPData)
		assert.Equal(t, []byte("new otp"), savedUser.SecondGuardian.OTPData.OTP)
	})
	t.Run("should succeed on the last allowed attempt", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numPuts := 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				return marshalUserForTest(t, args, *providedUserInfo), 1, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				if numPuts < maxConcurrentUpdateAttempts {
					return storage.ErrVersionMismatch
				}
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		assert.Nil(t, err)
		assert.Equal(t, providedUserInfo.FirstGuardian.PublicKey, guardian)
		assert.Equal(t, maxConcurrentUpdateAttempts, numPuts)
	})
	t.Run("insert conflict followed by version mismatch then success", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets, numInserts := 0, 0
		versions := make([]int64, 0)
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == 1 {
					return nil, 0, storage.ErrKeyNotFound
				}
				return marshalUserForTest(t, args, *providedUserInfo), int64(numGets), nil
			},
			InsertCalled: func(key, data []byte) error {
				numInserts++
				return storage.ErrKeyAlreadyExists
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				versions = append(versions, expectedVersion)
				if len(versions) == 1 {
					return storage.ErrVersionMismatch
				}
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		assert.Nil(t, err)
		assert.Equal(t, providedUserInfo.FirstGuardian.PublicKey, guardian)
		assert.Equal(t, 1, numInserts)
		assert.Equal(t, []int64{2, 3}, versions)
	})
	t.Run("insert conflict followed by repeated version mismatches should stop with ErrConcurrentUpdate", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets, numInserts, numPuts := 0, 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == 1 {
					return nil, 0, storage.ErrKeyNotFound
				}
				return marshalUserForTest(t, args, *providedUserInfo), 1, nil
			},
			InsertCalled: func(key, data []byte) error {
				numInserts++
				return storage.ErrKeyAlreadyExists
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		assert.Equal(t, ErrConcurrentUpdate, err)
		assert.Nil(t, guardian)
		assert.Equal(t, maxConcurrentUpdateAttempts, numGets)
		assert.Equal(t, 1, numInserts)
		assert.Equal(t, maxConcurrentUpdateAttempts-1, numPuts)
	})
	t.Run("re-read error after a conflict should be returned without more writes", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets, numPuts := 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == 1 {
					return marshalUserForTest(t, args, *providedUserInfo), 1, nil
				}
				return nil, 0, errExpected
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		assert.Equal(t, errExpected, err)
		assert.Nil(t, guardian)
		assert.Equal(t, 2, numGets)
		assert.Equal(t, 1, numPuts)
	})
	t.Run("user deleted after a conflict should register as new user", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets, numInserts := 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == 1 {
					return marshalUserForTest(t, args, *providedUserInfo), 1, nil
				}
				return nil, 0, storage.ErrKeyNotFound
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				return storage.ErrVersionMismatch
			},
			InsertCalled: func(key, data []byte) error {
				numInserts++
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		guardian, _, err := resolver.registerUser(userAddress, otp)
		assert.Nil(t, err)
		assert.Equal(t, providedUserInfo.FirstGuardian.PublicKey, guardian)
		assert.Equal(t, 1, numInserts)
	})
}

func TestIsConcurrentWriteError(t *testing.T) {
	t.Parallel()

	assert.True(t, isConcurrentWriteError(storage.ErrKeyAlreadyExists))
	assert.True(t, isConcurrentWriteError(storage.ErrVersionMismatch))
	assert.True(t, isConcurrentWriteError(fmt.Errorf("%w: wrapped", storage.ErrKeyAlreadyExists)))
	assert.True(t, isConcurrentWriteError(fmt.Errorf("%w: wrapped", storage.ErrVersionMismatch)))
	assert.False(t, isConcurrentWriteError(nil))
	assert.False(t, isConcurrentWriteError(errExpected))
	assert.False(t, isConcurrentWriteError(storage.ErrKeyNotFound))
	assert.False(t, isConcurrentWriteError(ErrConcurrentUpdate))
}

func TestServiceResolver_updateGuardianStateIfNeededConcurrentUpdates(t *testing.T) {
	t.Parallel()

	userAddress := []byte("user")
	guardian := providedUserInfo.FirstGuardian.PublicKey

	t.Run("usable guardian should not write", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				assert.Fail(t, "should not write")
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		userInfo := *providedUserInfo
		assert.Nil(t, resolver.updateGuardianStateIfNeeded(userAddress, userInfo, 1, guardian))
	})
	t.Run("unknown guardian should not write", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				assert.Fail(t, "should not write")
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		assert.Nil(t, resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, []byte("unknown")))
	})
	t.Run("should write the guardian as usable with the read version", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numPuts := 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				assert.Equal(t, int64(7), expectedVersion)
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		userInfo := pendingFirstGuardianUser([]byte("otp1"))
		assert.Nil(t, resolver.updateGuardianStateIfNeeded(userAddress, userInfo, 7, guardian))
		assert.Equal(t, 1, numPuts)
	})
	t.Run("mismatch with same otp and guardian already usable should succeed without writing", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numPuts := 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				freshUser := pendingFirstGuardianUser([]byte("otp1"))
				freshUser.FirstGuardian.State = core.Usable
				return marshalUserForTest(t, args, freshUser), 2, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		assert.Nil(t, resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, guardian))
		assert.Equal(t, 1, numPuts)
	})
	t.Run("mismatch with same otp still not usable should retry with the new version", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		versions := make([]int64, 0)
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				return marshalUserForTest(t, args, pendingFirstGuardianUser([]byte("otp1"))), 2, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				versions = append(versions, expectedVersion)
				if len(versions) == 1 {
					return storage.ErrVersionMismatch
				}
				return nil
			},
		}

		resolver, _ := NewServiceResolver(args)
		assert.Nil(t, resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, guardian))
		assert.Equal(t, []int64{1, 2}, versions)
	})
	t.Run("mismatch with changed otp should return ErrGuardianOTPChanged without writing", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numPuts := 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				return marshalUserForTest(t, args, pendingFirstGuardianUser([]byte("otp new"))), 2, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		err := resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, guardian)
		assert.Equal(t, ErrGuardianOTPChanged, err)
		assert.Equal(t, 1, numPuts)
	})
	t.Run("re-read error should be returned", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				return nil, 0, errExpected
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		err := resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, guardian)
		assert.Equal(t, errExpected, err)
	})
	t.Run("repeated mismatch should stop with ErrVerificationConflict", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets, numPuts := 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				return marshalUserForTest(t, args, pendingFirstGuardianUser([]byte("otp1"))), 2, nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		err := resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, guardian)
		assert.Equal(t, ErrVerificationConflict, err)
		assert.Equal(t, maxConcurrentUpdateAttempts, numPuts)
		assert.Equal(t, maxConcurrentUpdateAttempts, numGets)
	})
	t.Run("guardian made usable seen only in the last re-read should succeed", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		usableUser := pendingFirstGuardianUser([]byte("otp1"))
		usableUser.FirstGuardian.State = core.Usable
		numGets, numPuts := 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == maxConcurrentUpdateAttempts {
					return marshalUserForTest(t, args, usableUser), int64(numGets + 1), nil
				}
				return marshalUserForTest(t, args, pendingFirstGuardianUser([]byte("otp1"))), int64(numGets + 1), nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		err := resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, guardian)
		assert.Nil(t, err)
		assert.Equal(t, maxConcurrentUpdateAttempts, numPuts)
		assert.Equal(t, maxConcurrentUpdateAttempts, numGets)
	})
	t.Run("otp rotation seen only in the last re-read should return ErrGuardianOTPChanged", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		numGets, numPuts := 0, 0
		args.RegisteredUsersDB = &testscommon.ShardedStorageWithIndexStub{
			GetWithVersionCalled: func(key []byte) ([]byte, int64, error) {
				numGets++
				if numGets == maxConcurrentUpdateAttempts {
					return marshalUserForTest(t, args, pendingFirstGuardianUser([]byte("otp new"))), int64(numGets + 1), nil
				}
				return marshalUserForTest(t, args, pendingFirstGuardianUser([]byte("otp1"))), int64(numGets + 1), nil
			},
			PutIfVersionCalled: func(key, data []byte, expectedVersion int64) error {
				numPuts++
				return storage.ErrVersionMismatch
			},
		}

		resolver, _ := NewServiceResolver(args)
		err := resolver.updateGuardianStateIfNeeded(userAddress, pendingFirstGuardianUser([]byte("otp1")), 1, guardian)
		assert.Equal(t, ErrGuardianOTPChanged, err)
		assert.Equal(t, maxConcurrentUpdateAttempts, numPuts)
		assert.Equal(t, maxConcurrentUpdateAttempts, numGets)
	})
}

// each resolver has its own in-process lock, like separate instances sharing one database
func TestServiceResolver_RegisterUserFromMultipleInstances(t *testing.T) {
	t.Parallel()

	numInstances := 3
	numRequests := 30
	userAddress, _ := sdkData.NewAddressFromBech32String(usrAddr)

	runConcurrentRegistrations := func(t *testing.T, args ArgServiceResolver) (int, []*requests.OTP, map[string]int) {
		resolvers := make([]*serviceResolver, 0, numInstances)
		for i := 0; i < numInstances; i++ {
			resolver, err := NewServiceResolver(args)
			require.Nil(t, err)
			resolvers = append(resolvers, resolver)
		}

		var mut sync.Mutex
		successes := make([]*requests.OTP, 0)
		failures := make(map[string]int)
		var wg sync.WaitGroup
		wg.Add(numRequests)
		for i := 0; i < numRequests; i++ {
			go func(idx int) {
				defer wg.Done()
				otpInfo, _, err := resolvers[idx%numInstances].RegisterUser(userAddress, requests.RegistrationPayload{})

				mut.Lock()
				defer mut.Unlock()
				switch {
				case err == nil:
					successes = append(successes, otpInfo)
				case errors.Is(err, handlers.ErrRegistrationFailed):
					failures["too early"]++
				case errors.Is(err, ErrConcurrentUpdate):
					failures["conflict"]++
				default:
					failures[err.Error()]++
				}
			}(i)
		}
		wg.Wait()

		return len(successes), successes, failures
	}

	t.Run("new user", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		args.Config.DelayBetweenOTPWritesInSec = 10
		db := testscommon.NewShardedStorageWithIndexMock()
		args.RegisteredUsersDB = db
		counter := uint32(0)
		args.TOTPHandler = createUniqueTOTPHandler(&counter)

		numSuccesses, successes, failures := runConcurrentRegistrations(t, args)
		require.Equal(t, 1, numSuccesses, "failures: %v", failures)
		assert.Equal(t, numRequests-1, failures["too early"]+failures["conflict"], "failures: %v", failures)

		resolver, _ := NewServiceResolver(args)
		stored, version, err := resolver.getUserInfoWithVersion(userAddress.AddressBytes())
		require.Nil(t, err)
		assert.Equal(t, int64(1), version)
		assert.Equal(t, successes[0].Secret, string(stored.FirstGuardian.OTPData.OTP))
	})
	t.Run("existing user", func(t *testing.T) {
		t.Parallel()

		args := createMockArgs()
		args.Config.DelayBetweenOTPWritesInSec = 10
		db := testscommon.NewShardedStorageWithIndexMock()
		args.RegisteredUsersDB = db
		userInfo := *providedUserInfo
		require.Nil(t, db.Insert(userAddress.AddressBytes(), marshalUserForTest(t, args, userInfo)))
		counter := uint32(0)
		args.TOTPHandler = createUniqueTOTPHandler(&counter)

		numSuccesses, successes, failures := runConcurrentRegistrations(t, args)
		require.Equal(t, 1, numSuccesses, "failures: %v", failures)
		assert.Equal(t, numRequests-1, failures["too early"]+failures["conflict"], "failures: %v", failures)

		resolver, _ := NewServiceResolver(args)
		stored, version, err := resolver.getUserInfoWithVersion(userAddress.AddressBytes())
		require.Nil(t, err)
		assert.Equal(t, int64(2), version)
		assert.Equal(t, successes[0].Secret, string(stored.FirstGuardian.OTPData.OTP))
		assert.Equal(t, core.NotUsable, stored.FirstGuardian.State)
	})
}

func readStoredUser(t *testing.T, args ArgServiceResolver, db core.StorageWithIndex, userAddress []byte) (core.UserInfo, int64) {
	resolver, err := NewServiceResolver(args)
	require.Nil(t, err)
	resolver.registeredUsersDB = db
	userInfo, version, err := resolver.getUserInfoWithVersion(userAddress)
	require.Nil(t, err)
	return *userInfo, version
}

func TestServiceResolver_VerifyCodeInterleavedWithRegisterOnAnotherInstance(t *testing.T) {
	t.Parallel()

	userAddress, _ := sdkData.NewAddressFromBech32String(usrAddr)
	db := testscommon.NewShardedStorageWithIndexMock()
	registerArgs := createMockArgs()
	registerArgs.RegisteredUsersDB = db
	counter := uint32(0)
	registerArgs.TOTPHandler = createUniqueTOTPHandler(&counter)
	require.Nil(t, db.Insert(userAddress.AddressBytes(), marshalUserForTest(t, registerArgs, pendingFirstGuardianUser(providedUserInfo.FirstGuardian.OTPData.OTP))))
	registerInstance, _ := NewServiceResolver(registerArgs)

	// verify reads, then the other instance replaces the otp, then verify tries to write
	var registeredOTP *requests.OTP
	var registerErr error
	verifyArgs := createMockArgs()
	verifyArgs.RegisteredUsersDB = testscommon.NewInterleavingStorage(db, func() {
		registeredOTP, _, registerErr = registerInstance.RegisterUser(userAddress, requests.RegistrationPayload{})
	})
	verifyInstance, _ := NewServiceResolver(verifyArgs)

	_, err := verifyInstance.VerifyCode(userAddress, "userIp", requests.VerificationPayload{
		Code:       defaultFirstCode,
		SecondCode: defaultSecondCode,
		Guardian:   string(providedUserInfo.FirstGuardian.PublicKey),
	})
	require.Nil(t, registerErr)
	assert.Equal(t, ErrGuardianOTPChanged, err, "code was checked against a replaced otp")

	stored, version := readStoredUser(t, registerArgs, db, userAddress.AddressBytes())
	assert.Equal(t, int64(2), version)
	assert.Equal(t, registeredOTP.Secret, string(stored.FirstGuardian.OTPData.OTP), "new otp must not be overwritten")
	assert.Equal(t, core.NotUsable, stored.FirstGuardian.State)
}

func TestServiceResolver_RegisterInterleavedWithVerifyCodeOnAnotherInstance(t *testing.T) {
	t.Parallel()

	userAddress, _ := sdkData.NewAddressFromBech32String(usrAddr)
	db := testscommon.NewShardedStorageWithIndexMock()
	verifyArgs := createMockArgs()
	verifyArgs.RegisteredUsersDB = db
	require.Nil(t, db.Insert(userAddress.AddressBytes(), marshalUserForTest(t, verifyArgs, pendingFirstGuardianUser(providedUserInfo.FirstGuardian.OTPData.OTP))))
	verifyInstance, _ := NewServiceResolver(verifyArgs)

	// register reads, then the other instance activates the first guardian, then register tries to write
	var verifyErr error
	registerArgs := createMockArgs()
	counter := uint32(0)
	registerArgs.TOTPHandler = createUniqueTOTPHandler(&counter)
	registerArgs.HttpClientWrapper = &testscommon.HttpClientWrapperStub{
		GetGuardianDataCalled: func(ctx context.Context, address string) (*api.GuardianData, error) {
			return &api.GuardianData{
				ActiveGuardian: &api.Guardian{Address: string(providedUserInfo.FirstGuardian.PublicKey)},
			}, nil
		},
	}
	registerArgs.RegisteredUsersDB = testscommon.NewInterleavingStorage(db, func() {
		_, verifyErr = verifyInstance.VerifyCode(userAddress, "userIp", requests.VerificationPayload{
			Code:       defaultFirstCode,
			SecondCode: defaultSecondCode,
			Guardian:   string(providedUserInfo.FirstGuardian.PublicKey),
		})
	})
	registerInstance, _ := NewServiceResolver(registerArgs)

	otpInfo, guardian, err := registerInstance.RegisterUser(userAddress, requests.RegistrationPayload{})
	require.Nil(t, verifyErr)
	require.Nil(t, err)
	assert.Equal(t, string(providedUserInfo.SecondGuardian.PublicKey), guardian, "active first guardian must not be replaced")

	stored, version := readStoredUser(t, verifyArgs, db, userAddress.AddressBytes())
	assert.Equal(t, int64(3), version)
	assert.Equal(t, core.Usable, stored.FirstGuardian.State, "activation must not be lost")
	assert.Equal(t, providedUserInfo.FirstGuardian.OTPData, stored.FirstGuardian.OTPData)
	assert.Equal(t, core.NotUsable, stored.SecondGuardian.State)
	assert.Equal(t, otpInfo.Secret, string(stored.SecondGuardian.OTPData.OTP))
}

func TestServiceResolver_RegisterDifferentUsersFromMultipleInstancesShouldNotConflict(t *testing.T) {
	t.Parallel()

	numInstances := 3
	numUsers := 30
	db := testscommon.NewShardedStorageWithIndexMock()
	args := createMockArgs()
	args.RegisteredUsersDB = db
	counter := uint32(0)
	args.TOTPHandler = createUniqueTOTPHandler(&counter)

	resolvers := make([]*serviceResolver, 0, numInstances)
	for i := 0; i < numInstances; i++ {
		resolver, err := NewServiceResolver(args)
		require.Nil(t, err)
		resolvers = append(resolvers, resolver)
	}

	userAddresses := make([][]byte, numUsers)
	errs := make([]error, numUsers)
	secrets := make([]string, numUsers)
	var wg sync.WaitGroup
	wg.Add(numUsers)
	for i := 0; i < numUsers; i++ {
		pubKey := make([]byte, 32)
		_, err := rand.Read(pubKey)
		require.Nil(t, err)
		userAddresses[i] = pubKey

		go func(idx int) {
			defer wg.Done()
			otpInfo, _, errRegister := resolvers[idx%numInstances].RegisterUser(sdkData.NewAddressFromBytes(userAddresses[idx]), requests.RegistrationPayload{})
			errs[idx] = errRegister
			if otpInfo != nil {
				secrets[idx] = otpInfo.Secret
			}
		}(i)
	}
	wg.Wait()

	for i := 0; i < numUsers; i++ {
		require.Nil(t, errs[i], "user %d", i)
		stored, version := readStoredUser(t, args, db, userAddresses[i])
		assert.Equal(t, int64(1), version)
		assert.Equal(t, secrets[i], string(stored.FirstGuardian.OTPData.OTP))
	}
}
