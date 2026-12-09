package store

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 口令摘要方案：PBKDF2-HMAC-SHA256 + 16 字节随机盐。
// 旧版本使用 sha256("olh:v1:"+username+":"+password) 单轮摘要，登录成功后会自动升级为下面的格式。
const (
	passwordAlgo    = "pbkdf2-sha256"
	passwordIter    = 120000
	passwordSaltLen = 16
	passwordKeyLen  = 32
)

// HashPasswordPBKDF2 生成带随机盐的口令摘要，格式：pbkdf2-sha256$<iter>$<salt-hex>$<hash-hex>
func HashPasswordPBKDF2(password string) string {
	salt := make([]byte, passwordSaltLen)
	if _, err := rand.Read(salt); err != nil {
		// 熵源异常时退化为时间哈希，保证不产生全零盐
		sum := sha256.Sum256([]byte(time.Now().UTC().Format(time.RFC3339Nano)))
		copy(salt, sum[:])
	}
	dk := pbkdf2Key([]byte(password), salt, passwordIter, passwordKeyLen)
	return fmt.Sprintf("%s$%d$%s$%s", passwordAlgo, passwordIter, hex.EncodeToString(salt), hex.EncodeToString(dk))
}

// VerifyPassword 校验口令；第二个返回值表示该摘要仍是旧格式、需要在登录成功后重新计算
func VerifyPassword(username, password, stored string) (bool, bool) {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		return false, false
	}
	if strings.HasPrefix(stored, passwordAlgo+"$") {
		parts := strings.Split(stored, "$")
		if len(parts) != 4 {
			return false, false
		}
		iter, err := strconv.Atoi(parts[1])
		if err != nil || iter <= 0 || iter > 1000000 {
			return false, false
		}
		salt, err := hex.DecodeString(parts[2])
		if err != nil || len(salt) == 0 {
			return false, false
		}
		want, err := hex.DecodeString(parts[3])
		if err != nil || len(want) == 0 {
			return false, false
		}
		got := pbkdf2Key([]byte(password), salt, iter, len(want))
		return subtle.ConstantTimeCompare(got, want) == 1, false
	}
	// 兼容旧版摘要
	legacy := HashPassword(username, password)
	if subtle.ConstantTimeCompare([]byte(legacy), []byte(stored)) == 1 {
		return true, true
	}
	return false, false
}

// pbkdf2Key 按 RFC 8018 实现 PBKDF2-HMAC-SHA256（仅依赖标准库，避免引入新外部依赖）
func pbkdf2Key(password, salt []byte, iter, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hLen := prf.Size()
	numBlocks := (keyLen + hLen - 1) / hLen
	out := make([]byte, 0, numBlocks*hLen)
	u := make([]byte, hLen)
	t := make([]byte, hLen)
	block := make([]byte, len(salt)+4)
	copy(block, salt)
	for i := 1; i <= numBlocks; i++ {
		block[len(salt)] = byte(i >> 24)
		block[len(salt)+1] = byte(i >> 16)
		block[len(salt)+2] = byte(i >> 8)
		block[len(salt)+3] = byte(i)
		prf.Reset()
		_, _ = prf.Write(block)
		u = prf.Sum(u[:0])
		copy(t, u)
		for n := 2; n <= iter; n++ {
			prf.Reset()
			_, _ = prf.Write(u)
			u = prf.Sum(u[:0])
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}
