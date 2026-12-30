package render

import (
	"context"
	"errors"
	"image"
	"testing"
)

func animationOptions(style string) Options {
	opts := testOptions(style)
	opts.Width, opts.Height = 320, 180
	opts.DurationSeconds = 4
	opts.FPS = 2 // 8 frames, while up to 6 key frames produce real dissolves
	return opts
}

func captureAnimation(t *testing.T, opts Options, sources [][]byte) ([]image.Image, error) {
	t.Helper()
	renderer, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	frames := make([]image.Image, 0, renderer.FrameCount())
	var indexes []int
	err = renderer.RenderAnimated(context.Background(), sources, func(index int, frame image.Image) error {
		indexes = append(indexes, index)
		frames = append(frames, frame)
		return nil
	})
	if err == nil {
		if len(indexes) != len(frames) {
			t.Fatalf("emit index count mismatch: %d vs %d", len(indexes), len(frames))
		}
		for i, index := range indexes {
			if index != i {
				t.Fatalf("emit index[%d] = %d, want %d", i, index, i)
			}
		}
	}
	return frames, err
}

func TestAnimatedStyles(t *testing.T) {
	sources := testSources(t)
	for _, style := range []string{StyleFilmstrip, StyleDiagonal, StyleWedge} {
		style := style
		t.Run(style, func(t *testing.T) {
			opts := animationOptions(style)
			frames, err := captureAnimation(t, opts, sources)
			if err != nil {
				t.Fatalf("RenderAnimated: %v", err)
			}
			if len(frames) != 8 {
				t.Fatalf("got %d frames, want 8", len(frames))
			}
			digests := make(map[string]int)
			for index, frame := range frames {
				requireSize(t, frame, opts.Width, opts.Height)
				requireOpaque(t, frame)
				requireVaried(t, frame)
				digests[imageDigest(frame)]++
				if index == 0 {
					// keep a hash of the first frame for later assertions
				}
			}
			if len(digests) < 3 {
				t.Fatalf("%s animation produced only %d unique frames", style, len(digests))
			}
			if imageDigest(frames[0]) == imageDigest(frames[len(frames)-1]) {
				t.Fatalf("%s first and last frames are identical", style)
			}
		})
	}
}

func TestAnimatedFrameCountAndSize(t *testing.T) {
	sources := testSources(t)
	for _, style := range []string{StyleFilmstrip, StyleDiagonal, StyleWedge} {
		opts := animationOptions(style)
		opts.Width, opts.Height = 400, 225
		opts.DurationSeconds, opts.FPS = 2, 3
		renderer, err := New(opts)
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		count := 0
		err = renderer.RenderAnimated(context.Background(), sources, func(index int, frame image.Image) error {
			count++
			requireSize(t, frame, 400, 225)
			return nil
		})
		if err != nil {
			t.Fatalf("RenderAnimated(%s): %v", style, err)
		}
		if count != renderer.FrameCount() || count != 6 {
			t.Fatalf("RenderAnimated(%s) emitted %d frames, want 6", style, count)
		}
	}
}

func TestAnimationDirection(t *testing.T) {
	sources := testSources(t)
	firstHash := map[string]string{}
	secondHash := map[string]string{}
	for _, direction := range []string{"up", "down", "alternate"} {
		opts := animationOptions(StyleDiagonal)
		opts.DurationSeconds, opts.FPS = 2, 2 // 4 frames
		opts.AnimationDirection = direction
		renderer, err := New(opts)
		if err != nil {
			t.Fatalf("New(%s): %v", direction, err)
		}
		err = renderer.RenderAnimated(context.Background(), sources, func(index int, frame image.Image) error {
			switch index {
			case 0:
				firstHash[direction] = imageDigest(frame)
			case 1:
				secondHash[direction] = imageDigest(frame)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("RenderAnimated(%s): %v", direction, err)
		}
	}
	if firstHash["up"] != firstHash["down"] || firstHash["up"] != firstHash["alternate"] {
		t.Fatal("phase zero diagonal frame changed with animation direction")
	}
	if secondHash["up"] == secondHash["down"] {
		t.Fatal("up and down diagonal animations are identical")
	}
	if secondHash["up"] == secondHash["alternate"] {
		t.Fatal("up and alternate diagonal animations are identical")
	}
}

func TestAnimationCancellation(t *testing.T) {
	sources := testSources(t)
	opts := animationOptions(StyleDiagonal)

	renderer, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	emitted := 0
	err = renderer.RenderAnimated(ctx, sources, func(index int, frame image.Image) error {
		emitted++
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled RenderAnimated error = %v, want context.Canceled", err)
	}
	if emitted != 0 {
		t.Fatalf("pre-cancelled animation emitted %d frames", emitted)
	}

	ctx, cancel = context.WithCancel(context.Background())
	emitted = 0
	err = renderer.RenderAnimated(ctx, sources, func(index int, frame image.Image) error {
		emitted++
		if index == 1 {
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-stream cancellation error = %v, want context.Canceled", err)
	}
	if emitted != 2 {
		t.Fatalf("mid-stream cancellation emitted %d frames, want 2", emitted)
	}
}

func TestAnimationEmitError(t *testing.T) {
	sources := testSources(t)
	opts := animationOptions(StyleWedge)
	opts.DurationSeconds, opts.FPS = 2, 3 // 6 frames
	renderer, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sentinel := errors.New("stop encoding")
	emitted := 0
	err = renderer.RenderAnimated(context.Background(), sources, func(index int, frame image.Image) error {
		emitted++
		if index == 2 {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("emit error = %v, want sentinel", err)
	}
	if emitted != 3 {
		t.Fatalf("emitted %d frames before error, want 3", emitted)
	}
}

func TestAnimationRejectsEmptyInput(t *testing.T) {
	opts := animationOptions(StyleFilmstrip)
	renderer, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := renderer.RenderAnimated(context.Background(), nil, func(int, image.Image) error { return nil }); err == nil {
		t.Fatal("RenderAnimated accepted empty sources")
	}
	if err := renderer.RenderAnimated(context.Background(), testSources(t), nil); err == nil {
		t.Fatal("RenderAnimated accepted a nil emit callback")
	}
}
