package gateway

import (
	"strings"
	"testing"
)

func BenchmarkAdmissionText(b *testing.B) {
	for name, s := range map[string]string{"code": strings.Repeat("return items[i] + 1\n", 8000), "mixed": strings.Repeat("解释 func main() { return }\n", 6000)} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				countTextTokens(s)
			}
		})
	}
}

func TestAdmissionTextMatchesRuneCount(t *testing.T) {
	for n := 0; n < 17; n++ {
		for _, suffix := range []string{"", "中文", "\xff", "⚡️", "a界b", "\x00\xc0\x80"} {
			s := strings.Repeat("x", n) + suffix + strings.Repeat("y", n)
			ascii, other := 0, 0
			for _, r := range s {
				if r < 128 {
					ascii++
				} else {
					other++
				}
			}
			want := (ascii+3)/4 + (other*2+2)/3
			if got := countTextTokens(s); got != want {
				t.Fatalf("%q: got %d want %d", s, got, want)
			}
		}
	}
}
