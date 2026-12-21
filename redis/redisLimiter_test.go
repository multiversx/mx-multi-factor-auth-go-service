package redis_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redisClient "github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/multiversx/mx-multi-factor-auth-go-service/core"
	"github.com/multiversx/mx-multi-factor-auth-go-service/redis"
	"github.com/multiversx/mx-multi-factor-auth-go-service/testscommon"
)

var errExpected = errors.New("expected err")

func createMockRateLimiterArgs() redis.ArgsRateLimiter {
	return redis.ArgsRateLimiter{
		OperationTimeoutInSec: 10,
		FreezeFailureConfig: redis.FailureConfig{
			MaxFailures:      3,
			LimitPeriodInSec: 60,
		},
		SecurityModeFailureConfig: redis.FailureConfig{
			MaxFailures:      100,
			LimitPeriodInSec: 86400,
		},
		Storer: &testscommon.RedisClientStub{},
	}
}

func TestNewRateLimiter(t *testing.T) {
	t.Parallel()

	t.Run("invalid max failures fir freeze config", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.FreezeFailureConfig.MaxFailures = 0

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, rl)
		require.True(t, errors.Is(err, core.ErrInvalidValue))
	})

	t.Run("invalid limit period in seconds for freeze config", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.FreezeFailureConfig.LimitPeriodInSec = 0

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, rl)
		require.True(t, errors.Is(err, core.ErrInvalidValue))
	})

	t.Run("invalid security mode max failures", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.SecurityModeFailureConfig.MaxFailures = 0

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, rl)
		require.True(t, errors.Is(err, core.ErrInvalidValue))
	})

	t.Run("invalid security mode limit period in seconds", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.SecurityModeFailureConfig.LimitPeriodInSec = 0

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, rl)
		require.True(t, errors.Is(err, core.ErrInvalidValue))
	})

	t.Run("invalid operation timeout in seconds", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.OperationTimeoutInSec = 0

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, rl)
		require.True(t, errors.Is(err, core.ErrInvalidValue))
	})

	t.Run("nil redis rate limiter", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.Storer = nil

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, rl)
		require.True(t, errors.Is(err, redis.ErrNilRedisClientWrapper))
	})

	t.Run("should work", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		rl, err := redis.NewRateLimiter(args)
		require.NotNil(t, rl)
		require.False(t, rl.IsInterfaceNil())
		require.Nil(t, err)

		require.Equal(t, time.Duration(args.FreezeFailureConfig.LimitPeriodInSec)*time.Second, rl.Period(redis.NormalMode))
		require.Equal(t, time.Duration(args.SecurityModeFailureConfig.LimitPeriodInSec)*time.Second, rl.Period(redis.SecurityMode))
		require.Equal(t, int(args.FreezeFailureConfig.MaxFailures), rl.Rate(redis.NormalMode))
		require.Equal(t, int(args.SecurityModeFailureConfig.MaxFailures), rl.Rate(redis.SecurityMode))
	})
}

func TestCheckAllowed(t *testing.T) {
	t.Parallel()

	t.Run("returns err on storer increment fail", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.Storer = &testscommon.RedisClientStub{
			IncrementWithExpireCalled: func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
				return 0, 0, errExpected
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		modes := []redis.Mode{redis.NormalMode, redis.SecurityMode}
		for _, mode := range modes {
			res, err := rl.CheckAllowedAndIncreaseTrials("key", mode)
			require.Equal(t, errExpected, err)
			require.Nil(t, res)
		}
	})

	t.Run("should pass the mode period and allow persistence only in security mode", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		type call struct {
			ttl             time.Duration
			allowPersistent bool
		}
		calls := make([]call, 0)
		args.Storer = &testscommon.RedisClientStub{
			IncrementWithExpireCalled: func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
				calls = append(calls, call{ttl: ttl, allowPersistent: allowPersistent})
				return 1, ttl, nil
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		_, err = rl.CheckAllowedAndIncreaseTrials("key", redis.NormalMode)
		require.Nil(t, err)
		_, err = rl.CheckAllowedAndIncreaseTrials("key", redis.SecurityMode)
		require.Nil(t, err)

		expectedCalls := []call{
			{ttl: rl.Period(redis.NormalMode), allowPersistent: false},
			{ttl: rl.Period(redis.SecurityMode), allowPersistent: true},
		}
		require.Equal(t, expectedCalls, calls)
	})

	t.Run("should work on first try, when key was not previously set", func(t *testing.T) {
		t.Parallel()

		maxFailures := 3
		maxDuration := 10

		args := createMockRateLimiterArgs()
		args.FreezeFailureConfig.MaxFailures = int64(maxFailures)
		args.FreezeFailureConfig.LimitPeriodInSec = uint64(maxDuration)
		args.Storer = &testscommon.RedisClientStub{
			IncrementWithExpireCalled: func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
				return 1, ttl, nil
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		testData := []struct {
			mode               redis.Mode
			expectedRemaining  int
			expectedResetAfter time.Duration
		}{
			{redis.NormalMode, maxFailures - 1, time.Duration(maxDuration) * time.Second},
			{redis.SecurityMode, int(args.SecurityModeFailureConfig.MaxFailures) - 1, time.Duration(args.SecurityModeFailureConfig.LimitPeriodInSec) * time.Second},
		}
		for _, data := range testData {
			res, err := rl.CheckAllowedAndIncreaseTrials("key", data.mode)
			require.Nil(t, err)

			require.True(t, res.Allowed)
			require.Equal(t, data.expectedRemaining, res.Remaining)
			require.Equal(t, data.expectedResetAfter, res.ResetAfter)
		}
	})

	t.Run("should work on second try", func(t *testing.T) {
		t.Parallel()

		expRetryAfter := time.Second * time.Duration(6)

		args := createMockRateLimiterArgs()
		args.FreezeFailureConfig.MaxFailures = 3
		args.FreezeFailureConfig.LimitPeriodInSec = 10
		args.Storer = &testscommon.RedisClientStub{
			IncrementWithExpireCalled: func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
				return 2, expRetryAfter, nil
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		res, err := rl.CheckAllowedAndIncreaseTrials("key", redis.NormalMode)
		require.Nil(t, err)

		require.True(t, res.Allowed)
		require.Equal(t, 1, res.Remaining)
		require.Equal(t, expRetryAfter, res.ResetAfter)
	})

	t.Run("should block on persistent security mode", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.Storer = &testscommon.RedisClientStub{
			IncrementWithExpireCalled: func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
				return 0, redis.NoExpiryTTL, nil
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		res, err := rl.CheckAllowedAndIncreaseTrials("key", redis.SecurityMode)
		require.Nil(t, err)

		require.False(t, res.Allowed)
		require.Equal(t, 0, res.Remaining)
		require.Equal(t, time.Duration(core.NoExpiryValue)*time.Second, res.ResetAfter)
	})

	t.Run("should block on exceeded trials", func(t *testing.T) {
		t.Parallel()

		maxFailures := 3
		securityModeMaxFailures := 100

		args := createMockRateLimiterArgs()
		args.FreezeFailureConfig.MaxFailures = int64(maxFailures)
		args.FreezeFailureConfig.LimitPeriodInSec = 9
		args.SecurityModeFailureConfig.MaxFailures = int64(securityModeMaxFailures)
		args.SecurityModeFailureConfig.LimitPeriodInSec = 86400
		normalModeKey := "key"
		secureModeKey := "secureModeKey"

		testData := []struct {
			mode               redis.Mode
			key                string
			expectedResetAfter time.Duration
		}{
			{redis.NormalMode, normalModeKey, time.Second * time.Duration(args.FreezeFailureConfig.LimitPeriodInSec)},
			{redis.SecurityMode, secureModeKey, time.Second * time.Duration(args.SecurityModeFailureConfig.LimitPeriodInSec)},
		}

		unexpectedErr := errors.New("unexpected error")
		args.Storer = &testscommon.RedisClientStub{
			IncrementWithExpireCalled: func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
				switch key {
				case normalModeKey:
					return int64(maxFailures) + 1, ttl, nil
				case secureModeKey:
					return int64(securityModeMaxFailures) + 1, ttl, nil
				}

				return 0, 0, unexpectedErr
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		for _, data := range testData {
			res, err := rl.CheckAllowedAndIncreaseTrials(data.key, data.mode)
			require.Nil(t, err)

			require.False(t, res.Allowed)
			require.Equal(t, 0, res.Remaining)
			require.Equal(t, data.expectedResetAfter, res.ResetAfter)
		}
	})
}

func TestReset(t *testing.T) {
	t.Parallel()

	t.Run("should error", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{
			ResetCounterAndKeepTTLCalled: func(ctx context.Context, key string) error {
				return errExpected
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.Reset("key")
		require.Equal(t, errExpected, err)
	})
	t.Run("should work", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		wasCalled := false
		redisClient := &testscommon.RedisClientStub{
			ResetCounterAndKeepTTLCalled: func(ctx context.Context, key string) error {
				wasCalled = true
				return nil
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.Reset("key")
		require.Nil(t, err)
		require.True(t, wasCalled)
	})
}

func TestSetSecurityModeNoExpire(t *testing.T) {
	t.Parallel()

	t.Run("should work", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		redisClient := &testscommon.RedisClientStub{
			SetPersistCalled: func(ctx context.Context, key string) (bool, error) {
				return false, nil
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.SetSecurityModeNoExpire("key1")
		require.Nil(t, err)
	})

	t.Run("should fail", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{
			SetPersistCalled: func(ctx context.Context, key string) (bool, error) {
				return false, errExpected
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.SetSecurityModeNoExpire("key1")
		require.NotNil(t, err)
	})
}

func TestUnsetSecurityModeNoExpire(t *testing.T) {
	t.Parallel()

	t.Run("should return nil", func(t *testing.T) {
		t.Parallel()
		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.UnsetSecurityModeNoExpire("key1")
		require.Nil(t, err)
	})

	t.Run("should return nil because of ErrKeyNotExists", func(t *testing.T) {
		t.Parallel()
		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.UnsetSecurityModeNoExpire("key1")
		require.Nil(t, err)
	})

	t.Run("should call SetExpireIfNotExists", func(t *testing.T) {
		t.Parallel()
		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{
			SetExpireIfNotExistsCalled: func(ctx context.Context, key string, ttl time.Duration) (bool, error) {
				return false, errExpected
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.UnsetSecurityModeNoExpire("key1")
		require.Equal(t, errExpected, err)
	})

	t.Run("should return another error", func(t *testing.T) {
		t.Parallel()
		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{
			SetExpireIfNotExistsCalled: func(ctx context.Context, key string, ttl time.Duration) (bool, error) {
				return false, errExpected
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.UnsetSecurityModeNoExpire("key1")
		require.Equal(t, errExpected, err)
	})
}

func TestDecrementSecurityFailedTrials(t *testing.T) {
	t.Parallel()

	t.Run("should error", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{
			DecrementCalled: func(ctx context.Context, key string) (int64, error) {
				return 0, errExpected
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.DecrementSecurityFailedTrials("key")
		require.Equal(t, errExpected, err)
	})
	t.Run("should work", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		wasCalled := false
		redisClient := &testscommon.RedisClientStub{
			DecrementCalled: func(ctx context.Context, key string) (int64, error) {
				wasCalled = true
				return 0, nil
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.DecrementSecurityFailedTrials("key")
		require.Nil(t, err)
		require.True(t, wasCalled)
	})
}

func TestExtendSecurityMode(t *testing.T) {
	t.Parallel()

	t.Run("should error", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		redisClient := &testscommon.RedisClientStub{
			SetGreaterExpireTTLCalled: func(ctx context.Context, key string, ttl time.Duration) (bool, error) {
				return false, errExpected
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.ExtendSecurityMode("key")
		require.Equal(t, errExpected, err)
	})
	t.Run("should work", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()

		wasCalled := false
		redisClient := &testscommon.RedisClientStub{
			SetGreaterExpireTTLCalled: func(ctx context.Context, key string, ttl time.Duration) (bool, error) {
				wasCalled = true
				return true, nil
			},
		}
		args.Storer = redisClient

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		err = rl.ExtendSecurityMode("key")
		require.Nil(t, err)
		require.True(t, wasCalled)
	})
}

func TestRateLimiter_SetAllIfNoneExist(t *testing.T) {
	t.Parallel()

	t.Run("should error", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		args.Storer = &testscommon.RedisClientStub{
			SetAllIfNoneExistCalled: func(ctx context.Context, keys []string, ttl time.Duration) (bool, error) {
				return false, errExpected
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		wasSet, err := rl.SetAllIfNoneExist([]string{"key"}, time.Second)
		require.Equal(t, errExpected, err)
		require.False(t, wasSet)
	})
	t.Run("should work", func(t *testing.T) {
		t.Parallel()

		args := createMockRateLimiterArgs()
		providedTTL := time.Minute
		args.Storer = &testscommon.RedisClientStub{
			SetAllIfNoneExistCalled: func(ctx context.Context, keys []string, ttl time.Duration) (bool, error) {
				require.Equal(t, []string{"key1", "key2"}, keys)
				require.Equal(t, providedTTL, ttl)
				return true, nil
			},
		}

		rl, err := redis.NewRateLimiter(args)
		require.Nil(t, err)

		wasSet, err := rl.SetAllIfNoneExist([]string{"key1", "key2"}, providedTTL)
		require.Nil(t, err)
		require.True(t, wasSet)
	})
}

func TestConcurrentOperationsShouldWork(t *testing.T) {
	t.Parallel()

	type cacheEntry struct {
		value int64
		ttl   time.Duration
	}
	localCache := make(map[string]*cacheEntry, 0)
	mutLocalCache := sync.RWMutex{}

	args := createMockRateLimiterArgs()
	args.Storer = &testscommon.RedisClientStub{
		IncrementWithExpireCalled: func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
			mutLocalCache.Lock()
			defer mutLocalCache.Unlock()
			entry, has := localCache[key]
			if !has {
				entry = &cacheEntry{}
				localCache[key] = entry
			}

			entry.value++
			if entry.value == 1 {
				entry.ttl = ttl
			}

			return entry.value, entry.ttl, nil
		},
		ResetCounterAndKeepTTLCalled: func(ctx context.Context, key string) error {
			mutLocalCache.Lock()
			_, has := localCache[key]
			if has {
				localCache[key].value = 0
			}
			mutLocalCache.Unlock()

			return nil
		},
	}
	rl, err := redis.NewRateLimiter(args)
	assert.NoError(t, err)

	testKey := "test:key"
	testSecureModeKey := "test:secureModeKey"

	numCalls := 100
	wg := sync.WaitGroup{}
	wg.Add(numCalls)

	for i := 0; i < numCalls; i++ {
		go func(idx int) {
			switch idx {
			case 0:
				_, checkAllowedAndIncreaseTrialsErr := rl.CheckAllowedAndIncreaseTrials(testKey, redis.NormalMode)
				assert.NoError(t, checkAllowedAndIncreaseTrialsErr)
			case 1:
				_, checkAllowedAndIncreaseTrialsErr := rl.CheckAllowedAndIncreaseTrials(testSecureModeKey, redis.SecurityMode)
				assert.NoError(t, checkAllowedAndIncreaseTrialsErr)
			case 2:
				decrementError := rl.DecrementSecurityFailedTrials(testSecureModeKey)
				assert.NoError(t, decrementError)
			case 3:
				resetErr := rl.Reset(testKey)
				assert.NoError(t, resetErr)
			case 4:
				// do not check returned err, Reset might have been called
				_ = rl.ExtendSecurityMode(testKey)
			default:
				assert.Fail(t, "should have not been called")
			}

			wg.Done()
		}(i % 5)
	}

	wg.Wait()
}

func createRateLimiterOnServer(t *testing.T, server *miniredis.Miniredis) redis.RateLimiter {
	rcw, err := redis.NewRedisClientWrapper(redisClient.NewClient(&redisClient.Options{Addr: server.Addr()}))
	require.Nil(t, err)

	args := createMockRateLimiterArgs()
	args.FreezeFailureConfig = redis.FailureConfig{MaxFailures: 3, LimitPeriodInSec: 60}
	args.SecurityModeFailureConfig = redis.FailureConfig{MaxFailures: 100, LimitPeriodInSec: 3600}
	args.Storer = rcw
	rl, err := redis.NewRateLimiter(args)
	require.Nil(t, err)

	return rl
}

func TestRateLimiter_CountersAlwaysExpire(t *testing.T) {
	t.Parallel()

	key := "account:ip"
	t.Run("reset after the window expired should not leave a persistent counter", func(t *testing.T) {
		t.Parallel()

		server := miniredis.RunT(t)
		rl := createRateLimiterOnServer(t, server)

		res, err := rl.CheckAllowedAndIncreaseTrials(key, redis.NormalMode)
		require.Nil(t, err)
		require.True(t, res.Allowed)

		server.FastForward(rl.Period(redis.NormalMode))
		require.Nil(t, rl.Reset(key))
		require.False(t, server.Exists(key))

		res, err = rl.CheckAllowedAndIncreaseTrials(key, redis.NormalMode)
		require.Nil(t, err)
		require.True(t, res.Allowed)
		require.Equal(t, rl.Period(redis.NormalMode), server.TTL(key))
	})
	t.Run("counter left without ttl should get a new window in normal mode", func(t *testing.T) {
		t.Parallel()

		server := miniredis.RunT(t)
		rl := createRateLimiterOnServer(t, server)
		// left by an older version interrupted between INCR and EXPIRE
		require.Nil(t, server.Set(key, "1"))

		res, err := rl.CheckAllowedAndIncreaseTrials(key, redis.NormalMode)
		require.Nil(t, err)
		require.True(t, res.Allowed)
		require.Equal(t, 1, res.Remaining)
		require.Equal(t, rl.Period(redis.NormalMode), server.TTL(key))
	})
	t.Run("concurrent first attempts from two instances should leave a counter with ttl", func(t *testing.T) {
		t.Parallel()

		server := miniredis.RunT(t)
		instances := []redis.RateLimiter{createRateLimiterOnServer(t, server), createRateLimiterOnServer(t, server)}

		numCalls := 20
		wg := sync.WaitGroup{}
		wg.Add(numCalls)
		for i := 0; i < numCalls; i++ {
			go func(idx int) {
				defer wg.Done()
				res, errCheck := instances[idx%2].CheckAllowedAndIncreaseTrials(key, redis.NormalMode)
				assert.Nil(t, errCheck)
				assert.NotEqual(t, time.Duration(core.NoExpiryValue)*time.Second, res.ResetAfter)
			}(i)
		}
		wg.Wait()

		value, _ := server.Get(key)
		require.Equal(t, "20", value)
		require.Equal(t, instances[0].Period(redis.NormalMode), server.TTL(key))
	})
	t.Run("persistent security mode should survive concurrent checks until unset", func(t *testing.T) {
		t.Parallel()

		server := miniredis.RunT(t)
		instances := []redis.RateLimiter{createRateLimiterOnServer(t, server), createRateLimiterOnServer(t, server)}
		account := "account"

		_, err := instances[0].CheckAllowedAndIncreaseTrials(account, redis.SecurityMode)
		require.Nil(t, err)
		require.Nil(t, instances[0].SetSecurityModeNoExpire(account))

		wg := sync.WaitGroup{}
		wg.Add(10)
		for i := 0; i < 10; i++ {
			go func(idx int) {
				defer wg.Done()
				res, errCheck := instances[idx%2].CheckAllowedAndIncreaseTrials(account, redis.SecurityMode)
				assert.Nil(t, errCheck)
				assert.False(t, res.Allowed)
			}(i)
		}
		wg.Wait()
		require.Equal(t, time.Duration(0), server.TTL(account))

		require.Nil(t, instances[1].UnsetSecurityModeNoExpire(account))
		require.Equal(t, instances[1].Period(redis.SecurityMode), server.TTL(account))
	})
}
