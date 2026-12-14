package ws

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// F-16: connection caps refuse past per-user and global bounds.
func TestHubAdmitsCaps(t *testing.T) {
	h := NewHub(nil, nil, nil)
	h.MaxConns = 3
	h.MaxConnsPerUser = 2
	add := func(userID int64) {
		cl := &client{hub: h, user: &WsUser{ID: userID}}
		h.mu.Lock()
		h.clients[cl] = struct{}{}
		h.mu.Unlock()
	}
	require.True(t, h.admits(1))
	add(1)
	add(1)
	require.False(t, h.admits(1), "per-user cap")
	require.True(t, h.admits(2))
	add(2)
	require.False(t, h.admits(3), "global cap")
}
