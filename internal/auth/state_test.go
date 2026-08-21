package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVerifyStatePurpose(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	secret := []byte(strings.Repeat("s", 32))

	t.Run("admin intent survives signing", func(t *testing.T) {
		signed, err := signState(secret, oauthState{
			State: "nonce", ReturnTo: "https://comment.example.com/admin",
			Exp: now.Add(time.Minute).Unix(), Purpose: purposeAdmin,
		})
		require.NoError(t, err)

		got, err := verifyState(secret, signed, now)
		require.NoError(t, err)
		assert.Equal(t, purposeAdmin, got.Purpose)
	})

	t.Run("legacy empty intent is comment", func(t *testing.T) {
		signed, err := signState(secret, oauthState{
			State: "nonce", ReturnTo: "https://blog.example.com/post",
			Exp: now.Add(time.Minute).Unix(),
		})
		require.NoError(t, err)

		got, err := verifyState(secret, signed, now)
		require.NoError(t, err)
		assert.Equal(t, purposeComment, got.Purpose)
	})

	t.Run("unknown intent is rejected", func(t *testing.T) {
		signed, err := signState(secret, oauthState{
			State: "nonce", ReturnTo: "https://comment.example.com/admin",
			Exp: now.Add(time.Minute).Unix(), Purpose: oauthPurpose("other"),
		})
		require.NoError(t, err)

		_, err = verifyState(secret, signed, now)
		assert.ErrorContains(t, err, "purpose")
	})
}
