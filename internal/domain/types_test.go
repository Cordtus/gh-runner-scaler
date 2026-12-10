package domain

import "testing"

func TestStaticIPv4(t *testing.T) {
	cases := []struct {
		subnet string
		index  int
		want   string
		ok     bool
	}{
		{"192.168.99.0/24", 2, "192.168.99.2", true},
		{"192.168.99.0/24", 3, "192.168.99.3", true},
		{"192.168.99.0/24", 1, "", false}, // bridge gateway
		{"192.168.99.0/24", 0, "", false}, // network address
		{"192.168.99.0/24", 255, "", false},
		{"192.168.99.0/24", 254, "192.168.99.254", true},
		{"192.168.99.0/24", 256, "", false},
		{"10.0.0.0/8", 2, "10.0.0.2", true},
		{"10.0.0.0/8", 300, "10.0.1.44", true},
		{"not-a-subnet", 2, "", false},
		{"fd00::/64", 2, "", false},
	}
	for _, tc := range cases {
		got, err := StaticIPv4(tc.subnet, tc.index)
		if tc.ok {
			if err != nil || got != tc.want {
				t.Errorf("StaticIPv4(%q, %d) = %q, %v; want %q", tc.subnet, tc.index, got, err, tc.want)
			}
			continue
		}
		if err == nil {
			t.Errorf("StaticIPv4(%q, %d) = %q, want error", tc.subnet, tc.index, got)
		}
	}
}

func TestTrailingIndex(t *testing.T) {
	cases := []struct {
		name  string
		index int
		ok    bool
	}{
		{"gh-runner-2", 2, true},
		{"gh-runner-33", 33, true},
		{"gh-runner", 0, false},
		{"gh-runner-template", 0, false},
		{"gh-runner-primary", 0, false},
		{"auto-1", 1, true},
		{"x", 0, false},
		{"gh-runner-02", 0, false},
		{"2", 0, false}, // a bare number is not a runner name
	}
	for _, tc := range cases {
		index, ok := TrailingIndex(tc.name)
		if ok != tc.ok || (ok && index != tc.index) {
			t.Errorf("TrailingIndex(%q) = %d, %v; want %d, %v", tc.name, index, ok, tc.index, tc.ok)
		}
	}
}
