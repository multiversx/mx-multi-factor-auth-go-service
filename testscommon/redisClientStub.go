package testscommon

import (
	"context"
	"time"
)

// RedisClientStub -
type RedisClientStub struct {
	IncrementWithExpireCalled    func(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error)
	DecrementCalled              func(ctx context.Context, key string) (int64, error)
	SetExpireIfNotExistsCalled   func(ctx context.Context, key string, ttl time.Duration) (bool, error)
	SetPersistCalled             func(ctx context.Context, key string) (bool, error)
	SetGreaterExpireTTLCalled    func(ctx context.Context, key string, ttl time.Duration) (bool, error)
	ResetCounterAndKeepTTLCalled func(ctx context.Context, key string) error
	SetAllIfNoneExistCalled      func(ctx context.Context, keys []string, ttl time.Duration) (bool, error)
	IsConnectedCalled            func(ctx context.Context) bool
}

// IncrementWithExpire -
func (r *RedisClientStub) IncrementWithExpire(ctx context.Context, key string, ttl time.Duration, allowPersistent bool) (int64, time.Duration, error) {
	if r.IncrementWithExpireCalled != nil {
		return r.IncrementWithExpireCalled(ctx, key, ttl, allowPersistent)
	}

	return 0, 0, nil
}

// Decrement -
func (r *RedisClientStub) Decrement(ctx context.Context, key string) (int64, error) {
	if r.DecrementCalled != nil {
		return r.DecrementCalled(ctx, key)
	}
	return 0, nil
}

// SetExpireIfNotExists -
func (r *RedisClientStub) SetExpireIfNotExists(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if r.SetExpireIfNotExistsCalled != nil {
		return r.SetExpireIfNotExistsCalled(ctx, key, ttl)
	}

	return false, nil
}

// SetPersist -
func (r *RedisClientStub) SetPersist(ctx context.Context, key string) (bool, error) {
	if r.SetPersistCalled != nil {
		return r.SetPersistCalled(ctx, key)
	}
	return true, nil
}

// SetGreaterExpireTTL -
func (r *RedisClientStub) SetGreaterExpireTTL(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	if r.SetGreaterExpireTTLCalled != nil {
		return r.SetGreaterExpireTTLCalled(ctx, key, ttl)
	}

	return true, nil
}

// ResetCounterAndKeepTTL -
func (r *RedisClientStub) ResetCounterAndKeepTTL(ctx context.Context, key string) error {
	if r.ResetCounterAndKeepTTLCalled != nil {
		return r.ResetCounterAndKeepTTLCalled(ctx, key)
	}

	return nil
}

// SetAllIfNoneExist -
func (r *RedisClientStub) SetAllIfNoneExist(ctx context.Context, keys []string, ttl time.Duration) (bool, error) {
	if r.SetAllIfNoneExistCalled != nil {
		return r.SetAllIfNoneExistCalled(ctx, keys, ttl)
	}

	return true, nil
}

// IsConnected -
func (r *RedisClientStub) IsConnected(ctx context.Context) bool {
	if r.IsConnectedCalled != nil {
		return r.IsConnectedCalled(ctx)
	}

	return false
}

// IsInterfaceNil -
func (r *RedisClientStub) IsInterfaceNil() bool {
	return r == nil
}
