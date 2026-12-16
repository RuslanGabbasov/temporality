package execadapter

// Credential Broker (§9.2): резолв через источник, журнал использования,
// отсутствие кэша (каждый запрос идёт в источник — отзыв/ротация действуют
// немедленно), секреты не покидают транзитные значения.

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBrokerResolveThroughSource(t *testing.T) {
	source := MapSource{
		"ssh-prod": {
			User:               "deploy",
			PrivateKey:         []byte("PRIVATE-KEY"),
			Passphrase:         []byte("PHRASE"),
			HostKeyFingerprint: "SHA256:abc",
		},
	}
	cred, err := NewBroker(source, nil).Resolve(context.Background(), "ssh-prod", "connect")
	require.NoError(t, err)
	require.Equal(t, "deploy", cred.User)
	require.Equal(t, []byte("PRIVATE-KEY"), cred.PrivateKey)
	require.Equal(t, []byte("PHRASE"), cred.Passphrase)
	require.Equal(t, "SHA256:abc", cred.HostKeyFingerprint)
}

func TestBrokerUsageLog(t *testing.T) {
	var calls []string
	broker := NewBroker(MapSource{"ref": {User: "u", Password: []byte("pw")}},
		func(ref, operation string) {
			calls = append(calls, ref+"|"+operation)
		})
	_, err := broker.Resolve(context.Background(), "ref", "connect")
	require.NoError(t, err)
	require.Equal(t, []string{"ref|connect"}, calls)
	// Ошибка резолва не журналируется как использование.
	_, err = broker.Resolve(context.Background(), "missing", "connect")
	require.Error(t, err)
	require.Equal(t, []string{"ref|connect"}, calls)
}

func TestBrokerNoCache(t *testing.T) {
	// Требование отзыва/ротации (§9.2): каждый Resolve идёт в источник —
	// обновление или отзыв секрета видны уже на следующем Connect.
	source := &countingSource{MapSource: MapSource{"ref": {User: "u", Password: []byte("pw")}}}
	broker := NewBroker(source, nil)
	for i := 1; i <= 3; i++ {
		cred, err := broker.Resolve(context.Background(), "ref", "connect")
		require.NoError(t, err)
		require.Equal(t, []byte("pw"), cred.Password)
		require.Equal(t, int64(i), source.resolves.Load(), "каждый Resolve идёт в источник, кэша нет")
	}
}

type countingSource struct {
	MapSource
	resolves atomic.Int64
}

func (c *countingSource) Resolve(ctx context.Context, ref string) (Credential, error) {
	c.resolves.Add(1)
	return c.MapSource.Resolve(ctx, ref)
}

func TestBrokerResolvesOnEveryCall(t *testing.T) {
	source := &countingSource{MapSource: MapSource{"ref": {User: "u", Password: []byte("pw")}}}
	broker := NewBroker(source, nil)
	for i := 0; i < 3; i++ {
		_, err := broker.Resolve(context.Background(), "ref", "connect")
		require.NoError(t, err)
	}
	require.Equal(t, int64(3), source.resolves.Load())
}

func TestBrokerSecretsAreCopies(t *testing.T) {
	source := MapSource{"ref": {User: "u", Password: []byte("pw"), PrivateKey: []byte("key")}}
	broker := NewBroker(source, nil)

	cred, err := broker.Resolve(context.Background(), "ref", "connect")
	require.NoError(t, err)
	// Обнуление транзитного значения не стирает хранимый секрет.
	cred.Clear()
	require.Nil(t, cred.Password)
	require.Nil(t, cred.PrivateKey)

	again, err := broker.Resolve(context.Background(), "ref", "connect")
	require.NoError(t, err)
	require.Equal(t, []byte("pw"), again.Password)
	require.Equal(t, []byte("key"), again.PrivateKey)
}

func TestBrokerFailClosed(t *testing.T) {
	// Без источника секретов получить нечего — отказ.
	var nilBroker *Broker
	_, err := nilBroker.Resolve(context.Background(), "ref", "connect")
	require.Error(t, err)
	_, err = NewBroker(nil, nil).Resolve(context.Background(), "ref", "connect")
	require.Error(t, err)
	// Неизвестная ссылка — отказ, не пустые креды.
	_, err = NewBroker(MapSource{}, nil).Resolve(context.Background(), "ref", "connect")
	require.Error(t, err)
	require.Contains(t, err.Error(), "unknown credential ref")
	// Отменённый контекст — отказ до обращения к источнику.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = NewBroker(MapSource{"ref": {User: "u"}}, nil).Resolve(ctx, "ref", "connect")
	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
}

func TestCredentialClear(t *testing.T) {
	cred := Credential{User: "u", Password: []byte("pw"), Passphrase: []byte("ph"), PrivateKey: []byte("key")}
	cred.Clear()
	require.Equal(t, "u", cred.User)
	require.Nil(t, cred.Password)
	require.Nil(t, cred.Passphrase)
	require.Nil(t, cred.PrivateKey)
}
