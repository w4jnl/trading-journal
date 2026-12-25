package web

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestTokenContrast holds the design tokens to WCAG AA: every colour the app
// sets text in reaches 4.5:1 on every surface that text lies on, in both
// themes. A translucent surface is blended over the card it sits on.
func TestTokenContrast(t *testing.T) {
	raw, err := StaticFS.ReadFile("static/css/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(raw), "")
	block := func(selector string) map[string]string {
		i := strings.Index(css, "\n"+selector+" {")
		if i < 0 {
			t.Fatalf("no %s block in app.css", selector)
		}
		body := css[i:]
		body = body[:strings.Index(body, "\n}")]
		out := map[string]string{}
		for _, m := range regexp.MustCompile(`(--[\w-]+):\s*([^;]+);`).FindAllStringSubmatch(body, -1) {
			out[m[1]] = strings.TrimSpace(m[2])
		}
		return out
	}
	light := block(":root")
	dark := map[string]string{}
	for k, v := range light {
		dark[k] = v
	}
	for k, v := range block(`[data-theme="dark"]`) {
		dark[k] = v
	}

	surfaces := []string{"--bg", "--bg-elev", "--bg-sunken"}
	pairs := map[string][]string{
		"--fg":                  append([]string{"--bg-hover", "--accent-soft"}, surfaces...),
		"--fg-muted":            append([]string{"--bg-hover"}, surfaces...),
		"--fg-subtle":           surfaces,
		"--accent-text":         append([]string{"--accent-soft"}, surfaces...),
		"--pos-text":            append([]string{"--pos-soft"}, surfaces...),
		"--neg-text":            append([]string{"--neg-soft"}, surfaces...),
		"--warn-text":           append([]string{"--warn-soft"}, surfaces...),
		"--info-text":           append([]string{"--info-soft"}, surfaces...),
		"--accent-fg":           {"--accent-fill", "--accent-hover"},
		"--on-pos":              {"--pos-text"},
		"--on-neg":              {"--neg-text"},
		"--on-warn":             {"--warn-text"},
		"--on-info":             {"--info-text"},
		"--bg-elev":             {"--fg-muted", "--fg-subtle"}, // the neutral and empty tag chips
		"--cal-text-pos":        {"--cal-pos-1", "--cal-pos-2"},
		"--cal-text-neg":        {"--cal-neg-1", "--cal-neg-2"},
		"--cal-text-pos-strong": {"--cal-pos-3", "--cal-pos-4"},
		"--cal-text-neg-strong": {"--cal-neg-3", "--cal-neg-4"},
	}
	for name, tokens := range map[string]map[string]string{"light": light, "dark": dark} {
		card := parseColour(t, tokens, "--bg-elev").over(rgba{255, 255, 255, 1})
		for fg, bgs := range pairs {
			for _, bg := range bgs {
				b := parseColour(t, tokens, bg).over(card)
				f := parseColour(t, tokens, fg).over(b)
				if r := contrast(f, b); r < 4.5 {
					t.Errorf("%s: %s on %s is %.2f:1, want 4.5:1", name, fg, bg, r)
				}
			}
		}
	}
}

type rgba struct{ r, g, b, a float64 }

func (c rgba) over(b rgba) rgba {
	mix := func(x, y float64) float64 { return x*c.a + y*(1-c.a) }
	return rgba{mix(c.r, b.r), mix(c.g, b.g), mix(c.b, b.b), 1}
}

func parseColour(t *testing.T, tokens map[string]string, name string) rgba {
	t.Helper()
	v := tokens[name]
	for range 5 {
		m := regexp.MustCompile(`^var\((--[\w-]+)\)$`).FindStringSubmatch(v)
		if m == nil {
			break
		}
		v = tokens[m[1]]
	}
	if m := regexp.MustCompile(`^#([0-9a-fA-F]{6})$`).FindStringSubmatch(v); m != nil {
		n, _ := strconv.ParseUint(m[1], 16, 32)
		return rgba{float64(n >> 16), float64(n >> 8 & 255), float64(n & 255), 1}
	}
	var c rgba
	if _, err := fmt.Sscanf(strings.ReplaceAll(v, " ", ""), "rgba(%f,%f,%f,%f)", &c.r, &c.g, &c.b, &c.a); err != nil {
		t.Fatalf("%s: cannot read %q", name, v)
	}
	return c
}

func contrast(a, b rgba) float64 {
	lum := func(c rgba) float64 {
		lin := func(v float64) float64 {
			if v /= 255; v <= 0.04045 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(c.r) + 0.7152*lin(c.g) + 0.0722*lin(c.b)
	}
	x, y := lum(a), lum(b)
	return (math.Max(x, y) + 0.05) / (math.Min(x, y) + 0.05)
}
