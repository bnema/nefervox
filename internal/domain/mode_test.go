package domain_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"bnema.dev/nefervox/internal/domain"
)

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestPressCycle(t *testing.T) {
	const (
		d = domain.ModeDesktop
		h = domain.ModeHeadless
	)
	tog := func(m domain.CommandMode) domain.PressResult {
		return domain.PressResult{Kind: domain.PressToggled, Mode: m}
	}
	fin := func(m domain.CommandMode) domain.PressResult {
		return domain.PressResult{Kind: domain.PressFinish, Mode: m}
	}
	ign := func(m domain.CommandMode) domain.PressResult {
		return domain.PressResult{Kind: domain.PressIgnored, Mode: m}
	}
	tests := []struct {
		name   string
		start  domain.CommandMode
		window time.Duration
		at     []int
		want   []domain.PressResult
	}{
		{"finish after 500ms", d, ms(400), []int{500}, []domain.PressResult{fin(d)}},
		{"toggle toggle finish", d, ms(400), []int{100, 450, 900},
			[]domain.PressResult{tog(h), tog(d), fin(d)}},
		{"two toggles restore", h, ms(400), []int{100, 200},
			[]domain.PressResult{tog(d), tog(h)}},
		{"press after finish ignored", d, ms(400), []int{500, 510, 2000},
			[]domain.PressResult{fin(d), ign(d), ign(d)}},
		{"presses 0ms apart", d, ms(400), []int{0, 0},
			[]domain.PressResult{tog(h), tog(d)}},
		{"gap equal to window toggles", d, ms(400), []int{400},
			[]domain.PressResult{tog(h)}},
		{"gap just over window finishes", d, ms(400), []int{401},
			[]domain.PressResult{fin(d)}},
		{"gap measured from last toggle", d, ms(400), []int{300, 600, 1001},
			[]domain.PressResult{tog(h), tog(d), fin(d)}},
		{"default window", d, 0, []int{400, 801},
			[]domain.PressResult{tog(h), fin(h)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t0 := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
			c := domain.NewPressCycle(tt.start, t0, tt.window)
			require.Len(t, tt.want, len(tt.at))
			for i, at := range tt.at {
				assert.Equal(t, tt.want[i], c.Press(t0.Add(ms(at))), "press %d", i)
			}
		})
	}
}

func TestCommandMode(t *testing.T) {
	assert.Equal(t, domain.ModeHeadless, domain.ModeDesktop.Toggle())
	assert.Equal(t, domain.ModeDesktop, domain.ModeHeadless.Toggle())
	assert.Equal(t, domain.ModeNone, domain.ModeNone.Toggle())
	for _, m := range []domain.CommandMode{domain.ModeDesktop, domain.ModeHeadless} {
		got, err := domain.ParseCommandMode(m.String())
		require.NoError(t, err)
		assert.Equal(t, m, got)
	}
	_, err := domain.ParseCommandMode("garbage")
	assert.Error(t, err)
}
