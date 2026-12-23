package tunnel

import "testing"

func TestFECDesiredLimitThresholds(t *testing.T) {
	cases := []struct {
		loss float64
		max  int
		want int
	}{
		{0.0, 3, 0},
		{0.004, 3, 0},
		{0.0079, 3, 0},
		{0.008, 3, 1},
		{0.014, 3, 1},
		{0.015, 3, 2},
		{0.034, 3, 2},
		{0.035, 3, 3},
		{0.10, 3, 3},
		{0.0, 1, 0},
		{0.010, 1, 1},
		{0.02, 1, 1},
		{0.0, 0, 0},
	}
	for _, c := range cases {
		if got := fecDesiredLimit(c.loss, c.max); got != c.want {
			t.Errorf("fecDesiredLimit(%v, %d) = %d, want %d", c.loss, c.max, got, c.want)
		}
	}
}

func TestAutoFECEnabledDefault(t *testing.T) {
	if !autoFECEnabled(nil) {
		t.Fatal("omitted auto_fec must default to enabled")
	}
	f := false
	if autoFECEnabled(&f) {
		t.Fatal("explicit auto_fec=false must disable")
	}
	tr := true
	if !autoFECEnabled(&tr) {
		t.Fatal("explicit auto_fec=true must enable")
	}
}

