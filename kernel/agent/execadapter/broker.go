package execadapter

// Credential Broker (§9.2): граница между защищённым хранилищем секретов и
// адаптером подключения. Секреты не возвращаются агенту — Broker не является
// универсальным инструментом чтения секретов: его Resolve предназначен
// только для адаптера, который передаёт учётные данные в транспорт при
// установлении соединения и сразу их обнуляет (§9.1).

import (
	"context"
	"errors"
	"fmt"
)

// Credential — учётные данные подключения (§4.3, §9.2). Секретные поля
// (PrivateKey, Passphrase, Password) предназначены ТОЛЬКО адаптеру подключения
// и живут в транзитных значениях до завершения Connect; агент их не видит.
type Credential struct {
	User               string
	PrivateKey         []byte
	Passphrase         []byte
	Password           []byte
	HostKeyFingerprint string
}

// Clear обнуляет секретные поля. Вызывается адаптером сразу после
// использования, чтобы секреты не задерживались в памяти.
func (c *Credential) Clear() {
	zeroBytes(c.PrivateKey)
	zeroBytes(c.Passphrase)
	zeroBytes(c.Password)
	c.PrivateKey, c.Passphrase, c.Password = nil, nil, nil
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// CredentialSource — контракт хранилища секретов. Реализацию поверх
// защищённого хранилища Temporality подключают снаружи: интерфейс и есть
// контракт. source обязан возвращать КОПИИ секретных полей, чтобы обнуление
// получателем не стирало хранимые значения.
type CredentialSource interface {
	Resolve(ctx context.Context, ref string) (Credential, error)
}

// UsageLog — журнал использования секрета (§9.2): ссылка и тип операции.
type UsageLog func(ref, operation string)

// Broker — единственная точка получения секретов для адаптеров.
//
// Broker намеренно НЕ кэширует ничего: каждый Resolve идёт в источник, чтобы
// ротация и отзыв действовали немедленно — следующий Connect обязан получить
// уже обновлённую (или отозванную) учётную запись.
type Broker struct {
	source CredentialSource
	usage  UsageLog
}

// NewBroker создаёт брокер поверх источника секретов. usage может быть nil.
func NewBroker(source CredentialSource, usage UsageLog) *Broker {
	return &Broker{source: source, usage: usage}
}

// Resolve — единственный путь получения секрета (§9.2): вызывается только
// адаптером подключения, фиксирует использование в журнале и возвращает
// транзитное значение. Повторный вызов с той же ссылкой идёт в источник
// заново (см. комментарий к Broker о запрете кэша).
func (b *Broker) Resolve(ctx context.Context, ref, operation string) (Credential, error) {
	if b == nil || b.source == nil {
		return Credential{}, errors.New("execadapter: credential broker is not configured")
	}
	if err := ctx.Err(); err != nil {
		return Credential{}, fmt.Errorf("execadapter: resolve credential %q: %w", ref, err)
	}
	cred, err := b.source.Resolve(ctx, ref)
	if err != nil {
		return Credential{}, fmt.Errorf("execadapter: resolve credential %q: %w", ref, err)
	}
	if b.usage != nil {
		b.usage(ref, operation)
	}
	return cred, nil
}

// MapSource — in-memory источник секретов для тестов. Возвращает копии
// секретных полей (см. CredentialSource).
type MapSource map[string]Credential

// Resolve реализует CredentialSource.
func (m MapSource) Resolve(ctx context.Context, ref string) (Credential, error) {
	if err := ctx.Err(); err != nil {
		return Credential{}, err
	}
	cred, ok := m[ref]
	if !ok {
		return Credential{}, fmt.Errorf("execadapter: unknown credential ref %q", ref)
	}
	cred.PrivateKey = cloneBytes(cred.PrivateKey)
	cred.Passphrase = cloneBytes(cred.Passphrase)
	cred.Password = cloneBytes(cred.Password)
	return cred, nil
}

func cloneBytes(b []byte) []byte {
	if b == nil {
		return nil
	}
	out := make([]byte, len(b))
	copy(out, b)
	return out
}
