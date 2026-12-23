package tunnel

import "testing"

func TestSharedSendWindowSize(t *testing.T) {
	cases := []struct {
		base, active, want int
	}{
		{1536, 0, 1536},
		{1536, 1, 1536},
		{1536, 2, 768},
		{1536, 4, 384},
		{1536, 8, 192},
		{1024, 4, 256},
		{1024, 8, 128},
		{1024, 100, 64}, // floor
		{0, 4, 256},     // default base 1024
	}
	for _, c := range cases {
		if got := sharedSendWindowSize(c.base, c.active); got != c.want {
			t.Errorf("sharedSendWindowSize(%d,%d)=%d, want %d", c.base, c.active, got, c.want)
		}
	}
}
