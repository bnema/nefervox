package gui

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"bnema.dev/nefervox/internal/domain"
	"bnema.dev/zerowrap"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
)

func TestStackLogs(t *testing.T) {
	for _, level := range []zerolog.Level{zerolog.InfoLevel, zerolog.DebugLevel} {
		t.Run(level.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out bytes.Buffer
				s := messageStack{log: zerowrap.Logger{Logger: zerolog.New(&out).Level(level)}}
				msg := messageFor(domain.View{Phase: domain.PhaseError, Message: "é secret"})
				s.add(msg, time.Now())
				s.hover(true, time.Now())
				s.hover(true, time.Now())
				s.hover(false, time.Now())
				time.Sleep(4*time.Second + stackFade/2)
				s.expire(time.Now())
				time.Sleep(stackFade / 2)
				s.expire(time.Now())
				for _, event := range []string{"bubble shown", "bubble hover pause", "bubble hover resume", "bubble fade", "bubble removed"} {
					assert.Equal(t, 1, bytes.Count(out.Bytes(), []byte(`"message":"`+event+`"`)))
				}
				assert.Contains(t, out.String(), `"component":"overlay","id":"1","kind":"error","len":8,"message":"bubble shown"`)
				if level == zerolog.DebugLevel {
					assert.Contains(t, out.String(), `"level":"debug","component":"overlay","id":"1","text":"é secret","message":"bubble text"`)
				} else {
					assert.NotContains(t, out.String(), "secret")
				}
			})
		})
	}
}
