package kvstore

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/takutakahashi/agentapi-proxy/pkg/authzscope"
	"golang.org/x/sync/errgroup"
)

const (
	envelopeFormat  = "agentapi-kv-envelope/v1"
	dataKeySize     = 32
	maxEnvelopeSize = 16 << 20
)

var (
	ErrDecrypt                   = errors.New("kv value decryption failed")
	ErrPlaintextInEncryptedStore = errors.New("encrypted KV store contains a plaintext value")
	ErrEncryptedInPlaintextStore = errors.New("plaintext KV store contains an encrypted value")
)

// LocalKeyring provides envelope encryption with one active KEK and any number
// of read keys. Each configured key must be a 32-byte AES key.
type LocalKeyring struct {
	activeID string
	keys     map[string][]byte
}

type EnvelopeKeyring interface {
	ActiveKeyID() string
	GenerateDataKey(context.Context, Record) ([]byte, []byte, error)
	WrapDataKey(context.Context, string, []byte, Record) ([]byte, error)
	UnwrapDataKey(context.Context, string, []byte, Record) ([]byte, error)
}

func (k *LocalKeyring) ActiveKeyID() string { return k.activeID }

func (k *LocalKeyring) GenerateDataKey(_ context.Context, record Record) ([]byte, []byte, error) {
	dek := make([]byte, dataKeySize)
	if _, err := io.ReadFull(rand.Reader, dek); err != nil {
		return nil, nil, fmt.Errorf("generate KV data key: %w", err)
	}
	wrapped, err := wrapDEK(k.keys[k.activeID], dek, record)
	if err != nil {
		clear(dek)
		return nil, nil, err
	}
	return dek, wrapped, nil
}

func (k *LocalKeyring) WrapDataKey(_ context.Context, keyID string, dek []byte, record Record) ([]byte, error) {
	key, ok := k.keys[keyID]
	if !ok {
		return nil, ErrDecrypt
	}
	return wrapDEK(key, dek, record)
}

func (k *LocalKeyring) UnwrapDataKey(_ context.Context, keyID string, wrapped []byte, record Record) ([]byte, error) {
	key, ok := k.keys[keyID]
	if !ok {
		return nil, ErrDecrypt
	}
	return unwrapDEK(key, wrapped, record)
}

func NewLocalKeyring(activeID string, encodedKeys map[string]string) (*LocalKeyring, error) {
	activeID = strings.TrimSpace(activeID)
	if activeID == "" {
		return nil, errors.New("active KV encryption key ID is required")
	}
	if len(activeID) > 128 {
		return nil, errors.New("active KV encryption key ID is too long")
	}
	keys := make(map[string][]byte, len(encodedKeys))
	for id, encoded := range encodedKeys {
		if id == "" || len(id) > 128 {
			return nil, fmt.Errorf("invalid KV encryption key ID %q", id)
		}
		key, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("decode KV encryption key %q: %w", id, err)
		}
		if len(key) != dataKeySize {
			return nil, fmt.Errorf("KV encryption key %q must be 32 bytes, got %d", id, len(key))
		}
		keys[id] = key
	}
	if _, ok := keys[activeID]; !ok {
		return nil, fmt.Errorf("active KV encryption key %q is not in the keyring", activeID)
	}
	return &LocalKeyring{activeID: activeID, keys: keys}, nil
}

type encryptedStore struct {
	backend Store
	keyring EnvelopeKeyring
}

type RewrapResult struct {
	Selected  int
	Rewrapped int
	Skipped   int
}

// RewrapAll changes only the wrapped DEK of every encrypted record in a
// namespace to the active key. Callers must stop writers before invoking it.
func RewrapAll(ctx context.Context, backend Store, keyring EnvelopeKeyring, namespace string, dryRun bool) (RewrapResult, error) {
	return rewrapAll(ctx, backend, keyring, keyring, namespace, dryRun, false)
}

// RewrapAllWithKeyrings unwraps existing DEKs with source and wraps them with
// destination. This permits provider migrations without re-encrypting values.
func RewrapAllWithKeyrings(ctx context.Context, backend Store, source, destination EnvelopeKeyring, namespace string, dryRun bool) (RewrapResult, error) {
	return rewrapAll(ctx, backend, source, destination, namespace, dryRun, true)
}

func rewrapAll(ctx context.Context, backend Store, source, destination EnvelopeKeyring, namespace string, dryRun, force bool) (RewrapResult, error) {
	var result RewrapResult
	if source == nil || destination == nil {
		return result, errors.New("source and destination keyrings are required")
	}
	if mode, ok := backend.(interface{ expectEncryptedValues() }); ok {
		mode.expectEncryptedValues()
	}
	scanner, ok := backend.(Scanner)
	if !ok {
		return result, errors.New("KV backend does not support administrative scanning")
	}
	for _, kind := range []Kind{KindSecret, KindConfigMap} {
		records, err := scanner.Scan(ctx, ScanQuery{Kind: kind, Namespace: namespace})
		if err != nil {
			return result, err
		}
		for _, record := range records {
			result.Selected++
			envelope, err := parseEnvelope(record.Value)
			if err != nil {
				return result, fmt.Errorf("rewrap %s/%s: %w", kind, record.Key, ErrDecrypt)
			}
			dek, err := source.UnwrapDataKey(ctx, envelope.KeyID, envelope.WrappedDEK, record)
			alreadyDestination := false
			if err != nil && force {
				dek, err = destination.UnwrapDataKey(ctx, envelope.KeyID, envelope.WrappedDEK, record)
				alreadyDestination = err == nil
			}
			if err != nil {
				return result, fmt.Errorf("rewrap %s/%s: %w", kind, record.Key, ErrDecrypt)
			}
			needsRewrap := !alreadyDestination && (force || envelope.KeyID != destination.ActiveKeyID())
			if !force || alreadyDestination {
				if checker, ok := destination.(interface {
					NeedsRewrap(string, []byte, Record) bool
				}); ok {
					needsRewrap = checker.NeedsRewrap(envelope.KeyID, envelope.WrappedDEK, record)
				}
			}
			if !needsRewrap {
				clear(dek)
				result.Skipped++
				continue
			}
			wrapped, err := destination.WrapDataKey(ctx, destination.ActiveKeyID(), dek, record)
			clear(dek)
			if err != nil {
				return result, fmt.Errorf("rewrap %s/%s: %w", kind, record.Key, err)
			}
			if !dryRun {
				record.Value, err = marshalEnvelope(valueEnvelope{
					Format: envelopeFormat, KeyID: destination.ActiveKeyID(), WrappedDEK: wrapped,
					Nonce: envelope.Nonce, Ciphertext: envelope.Ciphertext,
				})
				if err != nil {
					return result, err
				}
				if _, err := backend.Update(ctx, record); err != nil {
					return result, fmt.Errorf("rewrap %s/%s: %w", kind, record.Key, err)
				}
			}
			result.Rewrapped++
		}
	}
	return result, nil
}

func NewEncryptedStore(backend Store, keyring EnvelopeKeyring) (Store, error) {
	if backend == nil || keyring == nil {
		return nil, errors.New("KV backend and encryption keyring are required")
	}
	if mode, ok := backend.(interface{ expectEncryptedValues() }); ok {
		mode.expectEncryptedValues()
	}
	return &encryptedStore{backend: backend, keyring: keyring}, nil
}

func (s *encryptedStore) Close() error {
	if closer, ok := s.keyring.(interface{ Close() }); ok {
		closer.Close()
	}
	return s.backend.Close()
}

func (s *encryptedStore) Create(ctx context.Context, record Record) (Record, error) {
	plaintext := append([]byte(nil), record.Value...)
	sealed, err := s.seal(ctx, &record)
	if err != nil {
		return Record{}, err
	}
	record.Value = sealed
	created, err := s.backend.Create(ctx, record)
	if err != nil {
		return Record{}, err
	}
	created.Value = plaintext
	return created, nil
}

func (s *encryptedStore) Update(ctx context.Context, record Record) (Record, error) {
	if _, restricted := authzscope.FromContext(ctx); restricted {
		actualLabels, err := documentLabels(record.Kind, record.Value)
		if err != nil {
			return Record{}, fmt.Errorf("extract KV document labels: %w", err)
		}
		if record.Labels != nil && !equalLabels(actualLabels, record.Labels) {
			return Record{}, errors.New("KV record labels do not match document labels")
		}
		record.Labels = actualLabels
		existing, err := s.backend.Get(ctx, record.Kind, record.Namespace, record.Key)
		if err != nil {
			return Record{}, err
		}
		if !authorizeRecord(ctx, existing, "update") {
			return Record{}, ErrNotFound
		}
		record.OwnerScope = ownerScopeForRecord(record)
		if existingScope := ownerScopeForRecord(existing); existingScope != record.OwnerScope {
			if !authzscope.IsOwnershipTransfer(ctx) || !authorizeRecord(ctx, record, "transfer") {
				return Record{}, ErrAccessDenied
			}
		}
	}
	plaintext := append([]byte(nil), record.Value...)
	sealed, err := s.seal(ctx, &record)
	if err != nil {
		return Record{}, err
	}
	record.Value = sealed
	updated, err := s.backend.Update(ctx, record)
	if err != nil {
		return Record{}, err
	}
	updated.Value = plaintext
	return updated, nil
}

func (s *encryptedStore) ApplyAtomically(ctx context.Context, mutations []Mutation) ([]Record, error) {
	backend, ok := s.backend.(AtomicMutator)
	if !ok {
		return nil, errors.New("encrypted KV backend does not support atomic updates")
	}
	sealed := make([]Mutation, len(mutations))
	plaintext := make([][]byte, len(mutations))
	for i, mutation := range mutations {
		sealed[i] = mutation
		if mutation.Type == MutationDelete {
			existing, err := s.backend.Get(ctx, mutation.Record.Kind, mutation.Record.Namespace, mutation.Record.Key)
			if err != nil {
				return nil, err
			}
			if !authorizeRecord(ctx, existing, "delete") {
				return nil, ErrNotFound
			}
			continue
		}
		if mutation.Type == MutationUpdate {
			if _, restricted := authzscope.FromContext(ctx); restricted {
				actualLabels, err := documentLabels(mutation.Record.Kind, mutation.Record.Value)
				if err != nil {
					return nil, fmt.Errorf("extract KV document labels: %w", err)
				}
				if mutation.Record.Labels != nil && !equalLabels(actualLabels, mutation.Record.Labels) {
					return nil, errors.New("KV record labels do not match document labels")
				}
				sealed[i].Record.Labels = actualLabels
				existing, err := s.backend.Get(ctx, mutation.Record.Kind, mutation.Record.Namespace, mutation.Record.Key)
				if err != nil {
					return nil, err
				}
				if !authorizeRecord(ctx, existing, "update") {
					return nil, ErrNotFound
				}
				if ownerScopeForRecord(existing) != ownerScopeForRecord(sealed[i].Record) {
					return nil, ErrAccessDenied
				}
			}
		}
		plaintext[i] = append([]byte(nil), mutation.Record.Value...)
		value, err := s.seal(ctx, &sealed[i].Record)
		if err != nil {
			return nil, err
		}
		sealed[i].Record.Value = value
	}
	updated, err := backend.ApplyAtomically(ctx, sealed)
	if err != nil {
		return nil, err
	}
	for i := range updated {
		if mutations[i].Type != MutationDelete {
			updated[i].Value = plaintext[i]
		}
	}
	return updated, nil
}

func (s *encryptedStore) Get(ctx context.Context, kind Kind, namespace, key string) (Record, error) {
	record, err := s.backend.Get(ctx, kind, namespace, key)
	if err != nil {
		return Record{}, err
	}
	if err := s.open(ctx, &record); err != nil {
		if errors.Is(err, ErrAccessDenied) {
			return Record{}, ErrNotFound
		}
		return Record{}, err
	}
	return record, nil
}

func (s *encryptedStore) Delete(ctx context.Context, kind Kind, namespace, key string, version int64) error {
	record, err := s.backend.Get(ctx, kind, namespace, key)
	if err != nil {
		return err
	}
	if !authorizeRecord(ctx, record, "delete") {
		return ErrNotFound
	}
	return s.backend.Delete(ctx, kind, namespace, key, version)
}

func (s *encryptedStore) List(ctx context.Context, query Query) ([]Record, error) {
	records, err := s.backend.List(ctx, query)
	if err != nil {
		return nil, err
	}
	return s.openList(ctx, records)
}

func (s *encryptedStore) openList(ctx context.Context, records []Record) ([]Record, error) {
	allowed := make([]bool, len(records))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(8)
	for i := range records {
		i := i
		group.Go(func() error {
			if err := s.open(groupCtx, &records[i]); err != nil {
				if errors.Is(err, ErrAccessDenied) {
					return nil
				}
				return err
			}
			allowed[i] = true
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	n := 0
	for i := range records {
		if !allowed[i] {
			continue
		}
		records[n] = records[i]
		n++
	}
	return records[:n], nil
}

func (s *encryptedStore) Scan(ctx context.Context, query ScanQuery) ([]Record, error) {
	scanner, ok := s.backend.(Scanner)
	if !ok {
		return nil, errors.New("encrypted KV backend does not support scanning")
	}
	records, err := scanner.Scan(ctx, query)
	if err != nil {
		return nil, err
	}
	n := 0
	for i := range records {
		if err := s.open(ctx, &records[i]); err != nil {
			if errors.Is(err, ErrAccessDenied) {
				continue
			}
			return nil, err
		}
		records[n] = records[i]
		n++
	}
	return records[:n], nil
}

type valueEnvelope struct {
	Format     string
	KeyID      string
	WrappedDEK []byte
	Nonce      []byte
	Ciphertext []byte
}

type envelopeJSON struct {
	Format     string `json:"format"`
	KeyID      string `json:"key_id"`
	WrappedDEK string `json:"wrapped_dek"`
	Nonce      string `json:"nonce"`
	Ciphertext string `json:"ciphertext"`
}

func (s *encryptedStore) seal(ctx context.Context, record *Record) ([]byte, error) {
	if guard, ok := s.backend.(interface{ validDocument(Record) bool }); ok && !guard.validDocument(*record) {
		return nil, errRetiredTask
	}
	actualLabels, err := documentLabels(record.Kind, record.Value)
	if err != nil {
		return nil, fmt.Errorf("extract KV document labels: %w", err)
	}
	if record.Labels != nil && !equalLabels(actualLabels, record.Labels) {
		return nil, errors.New("KV record labels do not match document labels")
	}
	record.Labels = actualLabels
	record.OwnerScope = ownerScopeForRecord(*record)
	if !authorizeRecord(ctx, *record, "write") {
		return nil, ErrAccessDenied
	}
	dek, wrappedDEK, err := s.keyring.GenerateDataKey(ctx, *record)
	if err != nil {
		return nil, err
	}
	defer clear(dek)

	dataAEAD, err := newGCM(dek)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, dataAEAD.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate KV value nonce: %w", err)
	}
	aad, err := recordAAD(*record)
	if err != nil {
		return nil, err
	}
	ciphertext := dataAEAD.Seal(nil, nonce, record.Value, aad)

	encoded, err := marshalEnvelope(valueEnvelope{
		Format: envelopeFormat, KeyID: s.keyring.ActiveKeyID(), WrappedDEK: wrappedDEK,
		Nonce: nonce, Ciphertext: ciphertext,
	})
	if err != nil {
		return nil, fmt.Errorf("encode KV envelope: %w", err)
	}
	if len(encoded) > maxEnvelopeSize {
		return nil, fmt.Errorf("KV envelope exceeds %d bytes", maxEnvelopeSize)
	}
	return encoded, nil
}

func marshalEnvelope(envelope valueEnvelope) ([]byte, error) {
	encoded, err := json.Marshal(envelopeJSON{
		Format: envelope.Format, KeyID: envelope.KeyID,
		WrappedDEK: base64.StdEncoding.EncodeToString(envelope.WrappedDEK),
		Nonce:      base64.StdEncoding.EncodeToString(envelope.Nonce),
		Ciphertext: base64.StdEncoding.EncodeToString(envelope.Ciphertext),
	})
	if err != nil {
		return nil, fmt.Errorf("encode KV envelope: %w", err)
	}
	if len(encoded) > maxEnvelopeSize {
		return nil, fmt.Errorf("KV envelope exceeds %d bytes", maxEnvelopeSize)
	}
	return encoded, nil
}

func (s *encryptedStore) open(ctx context.Context, record *Record) error {
	expectedScope := ownerScopeForRecord(*record)
	if record.OwnerScope != "" && record.OwnerScope != expectedScope {
		return ErrDecrypt
	}
	record.OwnerScope = expectedScope
	if !authorizeRecord(ctx, *record, "decrypt") {
		return ErrAccessDenied
	}
	if !isEnvelopeCandidate(record.Value) {
		return ErrPlaintextInEncryptedStore
	}
	envelope, err := parseEnvelope(record.Value)
	if err != nil {
		return ErrDecrypt
	}
	dek, err := s.keyring.UnwrapDataKey(ctx, envelope.KeyID, envelope.WrappedDEK, *record)
	if err != nil {
		return ErrDecrypt
	}
	defer clear(dek)
	dataAEAD, err := newGCM(dek)
	if err != nil || len(envelope.Nonce) != dataAEAD.NonceSize() {
		return ErrDecrypt
	}
	aad, err := recordAAD(*record)
	if err != nil {
		return ErrDecrypt
	}
	plaintext, err := dataAEAD.Open(nil, envelope.Nonce, envelope.Ciphertext, aad)
	if err != nil {
		return ErrDecrypt
	}
	actualLabels, err := documentLabels(record.Kind, plaintext)
	if err != nil || !equalLabels(actualLabels, record.Labels) {
		clear(plaintext)
		return ErrDecrypt
	}
	record.Value = plaintext
	if guard, ok := s.backend.(interface{ validDocument(Record) bool }); ok && !guard.validDocument(*record) {
		clear(plaintext)
		return errRetiredTask
	}
	return nil
}

func isEnvelopeCandidate(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	candidate := false
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return candidate
		}
		name, ok := nameToken.(string)
		if !ok {
			return candidate
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return candidate
		}
		switch name {
		case "key_id", "wrapped_dek", "nonce", "ciphertext":
			candidate = true
		case "format":
			var format string
			if json.Unmarshal(value, &format) == nil && format == envelopeFormat {
				candidate = true
			}
		}
	}
	return candidate
}

func wrapDEK(kek, dek []byte, record Record) ([]byte, error) {
	aead, err := newGCM(kek)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, fmt.Errorf("generate KV key-wrap nonce: %w", err)
	}
	return aead.Seal(nonce, nonce, dek, wrapAAD(record)), nil
}

func unwrapDEK(kek, wrapped []byte, record Record) ([]byte, error) {
	aead, err := newGCM(kek)
	if err != nil || len(wrapped) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrDecrypt
	}
	dek, err := aead.Open(nil, wrapped[:aead.NonceSize()], wrapped[aead.NonceSize():], wrapAAD(record))
	if err != nil || len(dek) != dataKeySize {
		clear(dek)
		return nil, ErrDecrypt
	}
	return dek, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create AES cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create AES-GCM: %w", err)
	}
	return aead, nil
}

func recordAAD(record Record) ([]byte, error) {
	return json.Marshal(struct {
		Format    string            `json:"format"`
		Kind      Kind              `json:"kind"`
		Namespace string            `json:"namespace"`
		Key       string            `json:"key"`
		Labels    map[string]string `json:"labels"`
	}{envelopeFormat, record.Kind, record.Namespace, record.Key, nonNilLabels(record.Labels)})
}

func wrapAAD(record Record) []byte {
	return []byte("agentapi-kv-dek/v1\x00" + string(record.Kind) + "\x00" + record.Namespace + "\x00" + record.Key)
}

func parseEnvelope(data []byte) (valueEnvelope, error) {
	if len(data) == 0 || len(data) > maxEnvelopeSize {
		return valueEnvelope{}, ErrDecrypt
	}
	if err := validateEnvelopeObject(data); err != nil {
		return valueEnvelope{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var raw envelopeJSON
	if err := decoder.Decode(&raw); err != nil {
		return valueEnvelope{}, err
	}
	if raw.Format != envelopeFormat || raw.KeyID == "" || len(raw.KeyID) > 128 {
		return valueEnvelope{}, ErrDecrypt
	}
	wrapped, err := base64.StdEncoding.Strict().DecodeString(raw.WrappedDEK)
	if err != nil {
		return valueEnvelope{}, err
	}
	nonce, err := base64.StdEncoding.Strict().DecodeString(raw.Nonce)
	if err != nil {
		return valueEnvelope{}, err
	}
	ciphertext, err := base64.StdEncoding.Strict().DecodeString(raw.Ciphertext)
	if err != nil || len(ciphertext) <= 16 {
		return valueEnvelope{}, ErrDecrypt
	}
	return valueEnvelope{Format: raw.Format, KeyID: raw.KeyID, WrappedDEK: wrapped, Nonce: nonce, Ciphertext: ciphertext}, nil
}

func validateEnvelopeObject(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return ErrDecrypt
	}
	allowed := map[string]bool{"format": true, "key_id": true, "wrapped_dek": true, "nonce": true, "ciphertext": true}
	seen := make(map[string]bool, len(allowed))
	for decoder.More() {
		nameToken, err := decoder.Token()
		if err != nil {
			return ErrDecrypt
		}
		name, ok := nameToken.(string)
		if !ok || !allowed[name] || seen[name] {
			return ErrDecrypt
		}
		seen[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return ErrDecrypt
		}
	}
	if _, err := decoder.Token(); err != nil || len(seen) != len(allowed) {
		return ErrDecrypt
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ErrDecrypt
	}
	return nil
}

func documentLabels(kind Kind, plaintext []byte) (map[string]string, error) {
	var document struct {
		Metadata struct {
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
	}
	if kind != KindSecret && kind != KindConfigMap {
		return nil, fmt.Errorf("unsupported KV kind %q", kind)
	}
	if err := json.Unmarshal(plaintext, &document); err != nil {
		return nil, err
	}
	return nonNilLabels(document.Metadata.Labels), nil
}

func nonNilLabels(value map[string]string) map[string]string {
	if value == nil {
		return map[string]string{}
	}
	return value
}

func equalLabels(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}
