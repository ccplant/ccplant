package esmcontrol

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"errors"
	"time"
)

// Only an opaque reference crosses the queue. The resume snapshot can
// include short-lived OAuth material; expire it even if the caller crashes.
func resumeCipher(token, ref string) (cipher.AEAD, error) {
	if token == "" || ref == "" {
		return nil, errors.New("missing resume binding")
	}
	key := sha256.Sum256([]byte("ccplant/session-resume/v1/" + ref + "/" + token))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (t *Tunnel) StageResume(ctx context.Context, session, ref, token string, raw []byte) (func(), error) {
	s, ok := t.store.(*RedisStore)
	if !ok {
		return nil, errors.New("runtime store unavailable")
	}
	a, err := resumeCipher(token, ref)
	if err != nil {
		return nil, err
	}
	key := commandKey(session) + ":resume:" + ref
	created, err := s.client.SetNX(ctx, key, a.Seal(nil, nil, raw, []byte(key)), 2*time.Minute).Result()
	if err != nil || !created {
		return nil, errors.New("resume snapshot unavailable")
	}
	return func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		s.client.Del(cleanup, key)
	}, nil
}

func (s *RedisStore) ReadResume(ctx context.Context, session, ref, token string) ([]byte, error) {
	a, err := resumeCipher(token, ref)
	if err != nil {
		return nil, err
	}
	key := commandKey(session) + ":resume:" + ref
	data, err := s.client.Get(ctx, key).Bytes()
	if err != nil {
		return nil, err
	}
	return a.Open(nil, nil, data, []byte(key))
}
