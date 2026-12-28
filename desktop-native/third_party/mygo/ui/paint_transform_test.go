package ui

import (
	"bytes"
	"testing"
	"time"
)

// sweepAt is an indeterminate bar's offset at t (0–1) of its loop, for a
// track w wide: from a third of it before its start to past its end.
func sweepAt(t, w float32) float32 { return (-1 + 4*t) * w / 3 }

func TestPaintDefaults(t *testing.T) {
	var e Element
	if e.PaintKeyframes("k", []Keyframe{{Value: 1}})(nil) != 0 ||
		e.PaintLoop("k", time.Second, Linear)(nil) != 0 || e.PaintSpin("k", time.Second)(nil) != 0 {
		t.Fatal("an absent element must return a callable zero")
	}
}

// TestPaintTranslateRepaintsAlone: a bar sweeping as it paints
// (PaintTranslate on PaintLoop) moves without building the view, on the
// endless animations' grid, the rest of the window still.
func TestPaintTranslateRepaintsAlone(t *testing.T) {
	bg, fg := Hex("#18181b"), Hex("#f4f4f5")
	builds := 0
	view := func(c *Context) {
		builds++
		Column(c).Fill().Background(bg).Padding(8).Gap(8).Children(func() {
			track := Box(c.Key("track")).Width(120).Height(6).Radius(3).Clip().Label("track").Background(fg.Alpha(.2))
			track.Children(func() {
				bar := Box(c.Key("bar")).WidthPercent(100.0 / 3).Height(6).Radius(3).Background(fg)
				l := track.PaintLoop("sweep", 1200*time.Millisecond, Linear)
				bar.PaintTranslate(func(p *Painter, r Rect) (float32, float32) { return sweepAt(l(p), 3*r.W), 0 })
			})
			Text(c, "Still").Label("still").FontSize(14).TextColor(fg)
		})
	}
	for _, focused := range []bool{true, false} {
		builds = 0
		tt := NewTester(view, 200, 80)
		tt.SetRefreshRate(120)
		tt.SetFocused(focused)
		tt.Frame()
		r, ok := tt.Find("track")
		if !ok {
			t.Fatal("no track")
		}
		s, _ := tt.Find("still")
		b0, pp0 := builds, tt.rt.partPaints
		i0, s0 := cropRectRGBA(tt.Image(), r, 1), cropRectRGBA(tt.Image(), s, 1)
		tt.Advance(time.Second)
		if builds != b0 {
			t.Errorf("focused %v: view built %d times while the bar swept, want 0", focused, builds-b0)
		}
		want := loopFPS
		if !focused {
			want = loopFPSBackground
		}
		if n := tt.rt.partPaints - pp0; n < want-2 || n > want+2 {
			t.Errorf("focused %v: the bar painted alone %d times in a second, want about %d", focused, n, want)
		}
		tt.Advance(123 * time.Millisecond)
		if bytes.Equal(i0, cropRectRGBA(tt.Image(), r, 1)) {
			t.Errorf("focused %v: the bar did not move", focused)
		}
		if !bytes.Equal(s0, cropRectRGBA(tt.Image(), s, 1)) {
			t.Errorf("focused %v: the still text changed", focused)
		}
	}
}

// TestPaintTransformPaintsAsBuilt: at the same moments, elements moved as
// they paint show the pixels the same transforms built show: a sweeping
// bar holding a text, dots bouncing each on its own phase, a ring
// spinning (Spinning on a box), one faded and moved at once, a blurred
// glow and a turned bar fading (PaintAlpha as Opacity); in a
// window, in a layer kept by Cache, and in a group's layer (Opacity over
// overlapping children), which shifts what it holds.
func TestPaintTransformPaintsAsBuilt(t *testing.T) {
	bg, fg := Hex("#18181b"), Hex("#f4f4f5")
	for _, mode := range []string{"window", "cache", "group"} {
		show := false
		mk := func(paint bool) *Tester {
			return NewTester(func(c *Context) {
				Column(c).Fill().Background(bg).Padding(8).Gap(8).Children(func() {
					if !show {
						return
					}
					host := Column(c.Key("host")).Gap(8).Padding(14).Background(bg)
					switch mode {
					case "cache":
						host.Cache()
					case "group":
						host.Opacity(.8)
					}
					host.Children(func() {
						track := Box(c.Key("track")).Width(120).Height(14).Radius(3).Clip().Label("track").Background(fg.Alpha(.2))
						track.Children(func() {
							bar := Row(c.Key("bar")).Width(40).Height(14).Radius(3).Background(fg).Children(func() {
								Text(c, "go").FontSize(11).TextColor(bg)
							})
							if paint {
								l := track.PaintLoop("sweep", 1500*time.Millisecond, EaseInOut)
								bar.PaintTranslate(func(p *Painter, r Rect) (float32, float32) { return sweepAt(l(p), 3*r.W), 0 })
							} else {
								bar.Translate(sweepAt(track.Loop("sweep", 1500*time.Millisecond, EaseInOut), 120), 0)
							}
						})
						Row(c.Key("dots")).Gap(4).Padding(6, 0).Label("dots").Children(func() {
							for i := range 3 {
								d := Box(c.Key(i)).Size(5, 5).Radius(2.5).Background(fg)
								bounce := func(v float32) float32 {
									v += float32(2-i) * .15
									v -= float32(int(v))
									if v < .5 {
										return -1.25 * (1 - 2*v)
									}
									return -1.25 * (v - .5) * 2
								}
								if paint {
									l := d.PaintLoop("bounce", time.Second, Linear)
									d.PaintTranslate(func(p *Painter, _ Rect) (float32, float32) { return 0, bounce(l(p)) })
								} else {
									d.Translate(0, bounce(d.Loop("bounce", time.Second, Linear)))
								}
							}
						})
						Row(c.Key("row")).Gap(8).Label("row").Children(func() {
							ring := Box(c.Key("ring")).Size(26, 26).Radius(13).BorderWidth(0, 0, 1.625, 0).BorderColor(fg)
							if paint {
								ring.Spinning("spin", time.Second)
							} else {
								ring.Rotate(ring.Spin("spin", time.Second))
							}
							// Alone: PaintAlpha fades children one by one, Opacity as a group.
							both := Box(c.Key("both")).Size(14, 14).Radius(2).Background(fg)
							if paint {
								l := both.PaintLoop("both", 800*time.Millisecond, Linear)
								both.PaintAlpha(func(p *Painter) float32 { return .4 + .6*l(p) })
								both.PaintTransform(func(p *Painter, _ Rect) Transform { return Translation(4*l(p), 0).Then(Rotation(90 * l(p))) })
							} else {
								v := both.Loop("both", 800*time.Millisecond, Linear)
								both.Opacity(.4+.6*v).Translate(4*v, 0).Rotate(90 * v)
							}
							// A blurred glow pulsing, and a turned bar fading.
							glow := Box(c.Key("glow")).Size(18, 18).Radius(9).Background(fg).Blur(3)
							bar := Box(c.Key("tick")).Size(12, 3).Radius(1.5).Background(fg).TransformOrigin(.5, .5).Rotate(30)
							if paint {
								l := glow.PaintLoop("pulse", 700*time.Millisecond, Linear)
								glow.PaintAlpha(func(p *Painter) float32 { return 1 - .5*l(p) })
								lt := bar.PaintLoop("fade", 900*time.Millisecond, Linear)
								bar.PaintAlpha(func(p *Painter) float32 { return 1 - .85*lt(p) })
							} else {
								glow.Opacity(1 - .5*glow.Loop("pulse", 700*time.Millisecond, Linear))
								bar.Opacity(1 - .85*bar.Loop("fade", 900*time.Millisecond, Linear))
							}
						})
					})
				})
			}, 200, 160)
		}
		built, painted := mk(false), mk(true)
		built.SetScale(2)
		painted.SetScale(2)
		built.now = time.Unix(1700000000, 0) // Fix the animation phase so pixel rounding is deterministic.
		painted.now = built.now
		show = true
		built.Frame()
		painted.Frame()
		moved := map[string]bool{}
		first := map[string][]byte{}
		for i := range 90 {
			for _, l := range []string{"track", "dots", "row"} {
				r, ok := built.Find(l)
				if !ok {
					t.Fatalf("no %s", l)
				}
				r = Rect{r.X - 6, r.Y - 6, r.W + 12, r.H + 12}
				img := cropRectRGBA(built.Image(), r, 2)
				if i == 0 {
					first[l] = img
				} else if !bytes.Equal(first[l], img) {
					moved[l] = true
				}
				pi := cropRectRGBA(painted.Image(), r, 2)
				if mode == "window" {
					if !bytes.Equal(img, pi) {
						t.Fatalf("%s: %s at step %d: painted otherwise than built", mode, l, i)
					}
					continue
				}
				// In a layer, whose space shifts positions and worlds, the
				// same transform sums in another order: an edge pixel may
				// round to its neighbouring coverage step.
				px, most := 0, 0
				for k := 0; k < len(img); k += 4 {
					d := 0
					for j := range 4 {
						v := int(img[k+j]) - int(pi[k+j])
						d = max(d, v, -v)
					}
					if d > 0 {
						px++
						most = max(most, d)
					}
				}
				if px > 2 || most > 24 {
					t.Fatalf("%s: %s at step %d: %d pixels painted otherwise than built, by up to %d", mode, l, i, px, most)
				}
			}
			built.Advance(11 * time.Millisecond)
			painted.Advance(11 * time.Millisecond)
		}
		if len(moved) != 3 {
			t.Errorf("%s: only %v moved", mode, moved)
		}
	}
}

// TestSpinningBoxRepaintsAlone: a box spinning as it paints turns without
// building the view; one given a transform before the spin turns as
// Rotate(Spin) did, built; and under reduced motion it stands still and
// asks for no frames.
func TestSpinningBoxRepaintsAlone(t *testing.T) {
	fg := Hex("#f4f4f5")
	for _, c := range []struct {
		name          string
		moved, reduce bool
		builds        bool
	}{{"spin", false, false, false}, {"moved", true, false, true}, {"reduce", false, true, false}} {
		builds := 0
		tt := NewTester(func(ctx *Context) {
			builds++
			ring := Box(ctx.Key("ring")).Size(26, 26).Radius(13).BorderWidth(0, 0, 2, 0).BorderColor(fg).Label("ring")
			if c.moved {
				ring.Translate(2, 0)
			}
			ring.Spinning("spin", time.Second)
		}, 60, 40)
		tt.SetRefreshRate(120)
		if c.reduce {
			tt.SetPreferences(Preferences{ReduceMotion: true})
		}
		tt.Frame()
		r, _ := tt.Find("ring")
		r = Rect{r.X - 4, r.Y - 4, r.W + 8, r.H + 8}
		b0, i0 := builds, cropRectRGBA(tt.Image(), r, 1)
		tt.Advance(437 * time.Millisecond)
		if got := builds != b0; got != c.builds {
			t.Errorf("%s: built %d times while it spun", c.name, builds-b0)
		}
		if turned := !bytes.Equal(i0, cropRectRGBA(tt.Image(), r, 1)); turned == c.reduce {
			t.Errorf("%s: turned %v", c.name, turned)
		}
		if c.reduce && tt.FramePending() {
			t.Errorf("%s: a still ring asks for frames", c.name)
		}
	}
}
