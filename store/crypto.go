package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	// EncPrefixV1 旧版主机存储（service/host_store.go）AES-256-GCM 密文前缀
	EncPrefixV1 = "enc:v1:"
	// EncPrefixV2 新版统一 MySQL 持久化 AES-256-GCM 密文前缀
	EncPrefixV2 = "enc:v2:"
)

var (
	// ErrSecretKeyMissing 未配置加密主密钥（KUBEA_SECRET_KEY / security.secret_key）
	ErrSecretKeyMissing = errors.New("encryption master key is empty")
	// ErrDecryptFailed 密文格式非法、密钥不匹配或篡改校验失败
	ErrDecryptFailed = errors.New("decrypt failed")
)

// SecretCipher 提供 enc:v2: 加密/解密与旧版 enc:v1: 兼容解密重加密能力
type SecretCipher struct {
	v2Key  [32]byte
	v1Keys [][32]byte
}

// NewSecretCipher 使用 KUBEA_SECRET_KEY 与可选旧版主密钥（用于 enc:v1: 迁移解密）构建加解密器
func NewSecretCipher(secretKey string, legacySecrets ...string) (*SecretCipher, error) {
	trimmed := strings.TrimSpace(secretKey)
	if trimmed == "" {
		return nil, ErrSecretKeyMissing
	}
	c := &SecretCipher{
		v2Key: deriveV2Key(trimmed),
	}
	// 同源秘钥本身也作为 enc:v1: 候选密钥（兼容早期通过 KUBEA_SECRET_KEY 写入的 enc:v1: 数据）
	c.AddLegacySecret(trimmed)
	for _, legacy := range legacySecrets {
		c.AddLegacySecret(legacy)
	}
	return c, nil
}

// AddLegacySecret 注册旧版主机主密钥原文（与 service/host_store.go 的 sha256(strings.TrimSpace(raw)) 一致）
func (c *SecretCipher) AddLegacySecret(raw string) {
	if c == nil {
		return
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	key := sha256.Sum256([]byte(trimmed))
	for _, existing := range c.v1Keys {
		if existing == key {
			return
		}
	}
	c.v1Keys = append(c.v1Keys, key)
}

func deriveV2Key(secret string) [32]byte {
	return sha256.Sum256([]byte("kubea:enc:v2:" + secret))
}

// Encrypt 使用 AES-256-GCM 加密明文并输出 enc:v2: 前缀密文；空串保持为空串
func (c *SecretCipher) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if c == nil {
		return "", ErrSecretKeyMissing
	}
	return sealGCM(c.v2Key, EncPrefixV2, plaintext)
}

// EncryptIfPlain 若输入已是 enc:v2: 则原样验证/保留；若是 enc:v1: 或明文则迁移重加密为 enc:v2:
func (c *SecretCipher) EncryptIfPlain(val string) (string, error) {
	if val == "" {
		return "", nil
	}
	if c == nil {
		return "", ErrSecretKeyMissing
	}
	plain, needsReencrypt, err := c.DecryptCompat(val)
	if err != nil {
		return "", err
	}
	if !needsReencrypt && strings.HasPrefix(val, EncPrefixV2) {
		return val, nil
	}
	return c.Encrypt(plain)
}

// Decrypt 严格解密 enc:v2: 或 enc:v1: 密文；明文输入（无前缀）视为非法密文返回 ErrDecryptFailed
func (c *SecretCipher) Decrypt(cipherText string) (string, error) {
	if cipherText == "" {
		return "", nil
	}
	if c == nil {
		return "", ErrSecretKeyMissing
	}
	switch {
	case strings.HasPrefix(cipherText, EncPrefixV2):
		plain, err := openGCM(c.v2Key, strings.TrimPrefix(cipherText, EncPrefixV2))
		if err != nil {
			return "", fmt.Errorf("%w: %v", ErrDecryptFailed, err)
		}
		return plain, nil
	case strings.HasPrefix(cipherText, EncPrefixV1):
		payload := strings.TrimPrefix(cipherText, EncPrefixV1)
		for _, k := range c.v1Keys {
			if plain, err := openGCM(k, payload); err == nil {
				return plain, nil
			}
		}
		return "", fmt.Errorf("%w: legacy enc:v1 key mismatch or corrupt payload", ErrDecryptFailed)
	default:
		return "", fmt.Errorf("%w: missing enc:v2:/enc:v1: prefix", ErrDecryptFailed)
	}
}

// DecryptCompat 兼容解密：支持 enc:v2:、legacy enc:v1: 及历史明文；第二个返回值标记是否应重加密为 enc:v2:
func (c *SecretCipher) DecryptCompat(val string) (plaintext string, needsReencrypt bool, err error) {
	if val == "" {
		return "", false, nil
	}
	if c == nil {
		return "", false, ErrSecretKeyMissing
	}
	if strings.HasPrefix(val, EncPrefixV2) {
		plain, derr := c.Decrypt(val)
		return plain, false, derr
	}
	if strings.HasPrefix(val, EncPrefixV1) {
		plain, derr := c.Decrypt(val)
		return plain, true, derr
	}
	return val, true, nil
}

// ReencryptToV2 将历史明文或 enc:v1: 密文升级为 enc:v2:；若已是合法 enc:v2: 则原样返回
func (c *SecretCipher) ReencryptToV2(val string) (encrypted string, changed bool, err error) {
	if val == "" {
		return "", false, nil
	}
	plain, needsReencrypt, err := c.DecryptCompat(val)
	if err != nil {
		return "", false, err
	}
	if !needsReencrypt {
		return val, false, nil
	}
	enc, err := c.Encrypt(plain)
	if err != nil {
		return "", false, err
	}
	return enc, true, nil
}

func (c *SecretCipher) deriveDomainKey(purpose string) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte("kubea:subkey:" + purpose + ":"))
	_, _ = h.Write(c.v2Key[:])
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// SealRawURL 使用与数据库静态密文隔离的域子密钥加密明文，并输出 URL 安全的 RawURLEncoding 密文（无前缀）。
func (c *SecretCipher) SealRawURL(purpose, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if c == nil {
		return "", ErrSecretKeyMissing
	}
	if strings.TrimSpace(purpose) == "" {
		return "", errors.New("subkey purpose is empty")
	}
	return sealGCMWithEncoding(c.deriveDomainKey(purpose), "", plaintext, base64.RawURLEncoding)
}

// OpenRawURL 使用域子密钥解密 SealRawURL 产出的 URL 安全密文。
func (c *SecretCipher) OpenRawURL(purpose, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	if c == nil {
		return "", ErrSecretKeyMissing
	}
	if strings.TrimSpace(purpose) == "" {
		return "", errors.New("subkey purpose is empty")
	}
	plain, err := openGCMWithEncoding(c.deriveDomainKey(purpose), encoded, base64.RawURLEncoding.Strict())
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrDecryptFailed, err)
	}
	return plain, nil
}

// EncryptLegacyV1ForTest 仅用于单测构造与 service/host_store.go 完全一致的 enc:v1: 历史密文样本
func EncryptLegacyV1ForTest(legacySecret, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	key := sha256.Sum256([]byte(strings.TrimSpace(legacySecret)))
	return sealGCM(key, EncPrefixV1, plaintext)
}

func sealGCM(key [32]byte, prefix, plaintext string) (string, error) {
	return sealGCMWithEncoding(key, prefix, plaintext, base64.StdEncoding)
}

func sealGCMWithEncoding(key [32]byte, prefix, plaintext string, enc *base64.Encoding) (string, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return prefix + enc.EncodeToString(sealed), nil
}

func openGCM(key [32]byte, encoded string) (string, error) {
	return openGCMWithEncoding(key, encoded, base64.StdEncoding)
}

func openGCMWithEncoding(key [32]byte, encoded string, enc *base64.Encoding) (string, error) {
	raw, err := enc.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext shorter than nonce")
	}
	nonce := raw[:gcm.NonceSize()]
	ct := raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
