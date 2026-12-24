package tui

// Port of pi v1.4.0 packages/tui/test/terminal-image.test.ts: the inline-image
// encoders, dimension parsers, cell-size math, the kitty placement registry and
// the text fallback.

import (
	"encoding/base64"
	"encoding/hex"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var osc8StripPattern = regexp.MustCompile("\x1b\\]8;;[^\x1b]*\x1b\\\\")

func withImageCapabilities(t *testing.T, images string, hyperlinks bool) {
	t.Helper()
	previous := GetTerminalCapabilities()
	previousCells := GetCellDimensions()
	t.Cleanup(func() {
		SetTerminalCapabilities(previous)
		SetCellDimensions(previousCells)
	})
	SetTerminalCapabilities(TerminalCapabilities{Images: images, TrueColor: true, Hyperlinks: hyperlinks})
}

func TestIterm2EncodingIncludesDecodedSize(t *testing.T) {
	sequence := EncodeITerm2("AAAA", Iterm2EncodeOptions{Width: "2", HasWidth: true, Height: "auto"})
	want := "\x1b]1337;File=inline=1;size=3;width=2;height=auto:AAAA\x07"
	if sequence != want {
		t.Fatalf("sequence = %q want %q", sequence, want)
	}
}

func TestKittyEncodingCursorMovement(t *testing.T) {
	move := false
	sequence := EncodeKitty("AAAA", KittyEncodeOptions{Columns: 2, HasColumns: true, Rows: 2, HasRows: true, MoveCursor: &move})
	if !strings.HasPrefix(sequence, "\x1b_Ga=T,f=100,q=2,C=1,c=2,r=2;") {
		t.Fatalf("sequence = %q", sequence)
	}
}

func TestKittyPlacementRowsFromControls(t *testing.T) {
	move := false
	sequence := EncodeKitty("AAAA", KittyEncodeOptions{Columns: 2, HasColumns: true, Rows: 3, HasRows: true, MoveCursor: &move})
	rows, ok := GetKittyImagePlacementRows(sequence)
	if !ok || rows != 3 {
		t.Fatalf("rows = %d ok = %v", rows, ok)
	}
}

func TestKittyDeleteSequences(t *testing.T) {
	if got := DeleteKittyImage(42); got != "\x1b_Ga=d,d=I,i=42,q=2\x1b\\" {
		t.Fatalf("deleteKittyImage = %q", got)
	}
	if got := DeleteAllKittyImages(); got != "\x1b_Ga=d,d=A,q=2\x1b\\" {
		t.Fatalf("deleteAllKittyImages = %q", got)
	}
	if got := DeleteAllKittyPlacements(); got != "\x1b_Ga=d,d=a,q=2\x1b\\" {
		t.Fatalf("deleteAllKittyPlacements = %q", got)
	}
}

func TestRenderImageDefaultCursorMovement(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 20, HeightPx: 20}, ImageRenderOptions{MaxWidthCells: 2})
	if !ok {
		t.Fatal("renderImage failed")
	}
	if strings.Contains(result.Sequence, ",C=1,") {
		t.Fatalf("unexpected C=1: %q", result.Sequence)
	}
	if result.Rows != 2 {
		t.Fatalf("rows = %d", result.Rows)
	}
}

func TestRenderImageNoCursorMovement(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	move := false
	result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 20, HeightPx: 20}, ImageRenderOptions{MaxWidthCells: 2, MoveCursor: &move})
	if !ok || !strings.Contains(result.Sequence, ",C=1,") || result.Rows != 2 {
		t.Fatalf("result = %+v", result)
	}
}

func TestRenderImageRegistersMetadataAndCrops(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	move := false
	result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 100, HeightPx: 100}, ImageRenderOptions{
		MaxWidthCells: 3, ImageID: 42, HasImageID: true, MoveCursor: &move,
	})
	if !ok {
		t.Fatal("renderImage failed")
	}
	metadata, ok := GetKittyImageMetadata(result.Sequence)
	if !ok || metadata != (KittyImageMetadata{ImageID: 42, Columns: 3, Rows: 3, WidthPx: 100, HeightPx: 100}) {
		t.Fatalf("metadata = %+v ok = %v", metadata, ok)
	}
	if cropped := CropKittyImageLine(result.Sequence, 2, 1); !strings.Contains(cropped, "y=66,h=34,r=1") {
		t.Fatalf("cropped = %q", cropped)
	}
}

func TestGetKittyImagePlacementForUploadedImage(t *testing.T) {
	RegisterKittyImageMetadata(KittyImageMetadata{ImageID: 42, Columns: 3, Rows: 3, WidthPx: 100, HeightPx: 100})
	move := false
	transmission := EncodeKitty(strings.Repeat("A", 8192), KittyEncodeOptions{
		Columns: 3, HasColumns: true, Rows: 3, HasRows: true, ImageID: 42, HasImageID: true, MoveCursor: &move,
	})
	line := "left " + CropKittyImageLine(transmission, 2, 1) + " right"
	placement, ok := GetKittyImagePlacement(line)
	if !ok {
		t.Fatal("no placement")
	}
	if rows, ok := GetKittyImagePlacementRows(line); !ok || rows != 1 {
		t.Fatalf("rows = %d ok = %v", rows, ok)
	}
	if placement.TransmissionBytes != len(line)-len("left ")-len(" right") {
		t.Fatalf("transmissionBytes = %d", placement.TransmissionBytes)
	}
	if placement.EstimatedDecodedBytes != 100*100*4 {
		t.Fatalf("estimatedDecodedBytes = %d", placement.EstimatedDecodedBytes)
	}
	if placement.Rows != 1 {
		t.Fatalf("placement.Rows = %d", placement.Rows)
	}
	wantSequence := "\x1b_Ga=p,q=2,C=1,c=3,i=42,y=66,h=34,r=1\x1b\\"
	if placement.Sequence != wantSequence {
		t.Fatalf("sequence = %q want %q", placement.Sequence, wantSequence)
	}
	if placement.ReplacementLine != "left "+placement.Sequence+" right" {
		t.Fatalf("replacementLine = %q", placement.ReplacementLine)
	}
	if strings.Contains(placement.ReplacementLine, "AAAA") {
		t.Fatalf("replacementLine kept the payload: %q", placement.ReplacementLine)
	}
}

func TestRenderImageHonorsMaxHeight(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	maxHeight := 5
	result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 10, HeightPx: 100}, ImageRenderOptions{MaxWidthCells: 10, MaxHeightCells: &maxHeight})
	if !ok || result.Rows != 5 || !strings.Contains(result.Sequence, ",c=1,r=5") {
		t.Fatalf("result = %+v", result)
	}
}

func TestImageComponentCapsHeightToSquareBox(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 20})
	maxWidth := 10
	image := NewImageComponent("AAAA", "image/png", ImageTheme{FallbackColor: func(value string) string { return value }},
		ImageOptions{MaxWidthCells: &maxWidth}, &ImageDimensions{WidthPx: 10, HeightPx: 100})
	lines := image.Render(12)
	if len(lines) != 5 || !strings.Contains(lines[0], ",c=1,r=5") {
		t.Fatalf("lines = %d %q", len(lines), lines)
	}
}

func TestImageComponentPlacesSequenceOnFirstLine(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	maxWidth := 2
	image := NewImageComponent("AAAA", "image/png", ImageTheme{FallbackColor: func(value string) string { return value }},
		ImageOptions{MaxWidthCells: &maxWidth}, &ImageDimensions{WidthPx: 20, HeightPx: 20})
	lines := image.Render(4)
	imageID, ok := image.GetImageID()
	if !ok {
		t.Fatal("no image id")
	}
	if !strings.HasPrefix(lines[0], "\x1b_G") || !strings.Contains(lines[0], ",C=1,") ||
		!strings.Contains(lines[0], ",i="+strconv.Itoa(imageID)) || !strings.HasSuffix(lines[0], "\x1b\\") {
		t.Fatalf("first line = %q", lines[0])
	}
	if len(lines) != 2 || lines[1] != "" {
		t.Fatalf("lines = %q", lines)
	}
}

func TestImageComponentTruncatesLongFallback(t *testing.T) {
	withImageCapabilities(t, "", false)
	home := t.TempDir()
	t.Setenv("HOME", home)
	longPath := filepath.Join(home, "images", strings.Repeat("generated-image-with-a-very-long-absolute-path", 4)+".png")
	width := 40
	image := NewImageComponent("AAAA", "image/png", ImageTheme{FallbackColor: func(value string) string { return "\x1b[33m" + value + "\x1b[0m" }},
		ImageOptions{Filename: longPath}, &ImageDimensions{WidthPx: 1280, HeightPx: 720})
	lines := image.Render(width)
	if len(lines) != 1 {
		t.Fatalf("lines = %d", len(lines))
	}
	if VisibleWidth(lines[0]) > width {
		t.Fatalf("fallback wider than %d: %q", width, lines[0])
	}
	if !strings.Contains(lines[0], "...") || !strings.Contains(lines[0], "~") {
		t.Fatalf("fallback = %q", lines[0])
	}
}

func TestImageCellSizingKitty(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)

	t.Run("thin image reserves one row", func(t *testing.T) {
		SetCellDimensions(CellDimensions{WidthPx: 9, HeightPx: 18})
		result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 1200, HeightPx: 12}, ImageRenderOptions{MaxWidthCells: 60})
		if !ok || result.Rows != 1 || !strings.Contains(result.Sequence, ",c=60,r=1;") {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("width changes keep placement and crop metadata consistent", func(t *testing.T) {
		SetCellDimensions(CellDimensions{WidthPx: 9, HeightPx: 18})
		maxWidth := 60
		imageID := 8938
		image := NewImageComponent("AAAA", "image/png", ImageTheme{FallbackColor: func(value string) string { return value }},
			ImageOptions{MaxWidthCells: &maxWidth, ImageID: &imageID}, &ImageDimensions{WidthPx: 615, HeightPx: 86})
		lines := image.Render(62)
		if len(lines) != 4 || lines[1] != "" || lines[2] != "" || lines[3] != "" {
			t.Fatalf("lines = %q", lines)
		}
		if !strings.Contains(lines[0], ",c=60,r=4,i=8938;") {
			t.Fatalf("first line = %q", lines[0])
		}
		metadata, ok := GetKittyImageMetadata(lines[0])
		if !ok || metadata != (KittyImageMetadata{ImageID: 8938, Columns: 60, Rows: 4, WidthPx: 615, HeightPx: 86}) {
			t.Fatalf("metadata = %+v ok = %v", metadata, ok)
		}
		cropped := CropKittyImageLine(lines[0], 1, 2)
		placement, ok := GetKittyImagePlacement(cropped)
		if !ok || placement.Sequence != "\x1b_Ga=p,q=2,C=1,c=60,i=8938,y=21,h=44,r=2\x1b\\" {
			t.Fatalf("placement = %+v ok = %v", placement, ok)
		}
		narrower := image.Render(32)
		if len(narrower) != 2 || !strings.Contains(narrower[0], ",c=30,r=2,i=8938;") {
			t.Fatalf("narrower = %q", narrower)
		}
		if metadata, ok := GetKittyImageMetadata(narrower[0]); !ok || metadata.Rows != 2 {
			t.Fatalf("narrower metadata = %+v ok = %v", metadata, ok)
		}
	})

	t.Run("keeps ceiling placement when rounding down would distort more", func(t *testing.T) {
		SetCellDimensions(CellDimensions{WidthPx: 15, HeightPx: 28})
		result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 615, HeightPx: 86}, ImageRenderOptions{MaxWidthCells: 60})
		if !ok || result.Rows != 5 || !strings.Contains(result.Sequence, ",c=60,r=5;") {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("height-limited columns stay consistent", func(t *testing.T) {
		SetCellDimensions(CellDimensions{WidthPx: 14, HeightPx: 28})
		maxWidth := 30
		imageID := 8938
		image := NewImageComponent("AAAA", "image/png", ImageTheme{FallbackColor: func(value string) string { return value }},
			ImageOptions{MaxWidthCells: &maxWidth, ImageID: &imageID}, &ImageDimensions{WidthPx: 400, HeightPx: 900})
		lines := image.Render(32)
		if len(lines) != 15 || !strings.Contains(lines[0], ",c=13,r=15,i=8938;") {
			t.Fatalf("lines = %d first = %q", len(lines), lines[0])
		}
		cropped := CropKittyImageLine(lines[0], 1, 2)
		placement, ok := GetKittyImagePlacement(cropped)
		if !ok || placement.Sequence != "\x1b_Ga=p,q=2,C=1,c=13,i=8938,y=60,h=120,r=2\x1b\\" {
			t.Fatalf("placement = %+v ok = %v", placement, ok)
		}
		narrower := image.Render(22)
		if len(narrower) != 10 || !strings.Contains(narrower[0], ",c=9,r=10,i=8938;") {
			t.Fatalf("narrower = %d %q", len(narrower), narrower[0])
		}
	})

	t.Run("thin widths choose by proportions", func(t *testing.T) {
		SetCellDimensions(CellDimensions{WidthPx: 1, HeightPx: 1})
		maxHeight := 10
		for _, testCase := range []struct {
			widthPx int
			columns int
		}{{1, 1}, {140, 1}, {149, 2}} {
			result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: testCase.widthPx, HeightPx: 1000}, ImageRenderOptions{
				MaxWidthCells: 30, MaxHeightCells: &maxHeight,
			})
			if !ok || result.Columns != testCase.columns || result.Rows != 10 {
				t.Fatalf("widthPx %d: result = %+v", testCase.widthPx, result)
			}
			if !strings.Contains(result.Sequence, ",c="+strconv.Itoa(testCase.columns)+",r=10;") {
				t.Fatalf("widthPx %d: sequence = %q", testCase.widthPx, result.Sequence)
			}
		}
	})
}

func TestImageCellSizingITerm2(t *testing.T) {
	withImageCapabilities(t, ImageProtocolITerm2, true)

	t.Run("ceiling width when height-limited", func(t *testing.T) {
		SetCellDimensions(CellDimensions{WidthPx: 14, HeightPx: 28})
		maxHeight := 15
		result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 400, HeightPx: 900}, ImageRenderOptions{MaxWidthCells: 30, MaxHeightCells: &maxHeight})
		if !ok || result.Columns != 14 || result.Rows != 15 {
			t.Fatalf("result = %+v", result)
		}
		want := "\x1b]1337;File=inline=1;size=3;width=14;height=auto:AAAA\x07"
		if result.Sequence != want {
			t.Fatalf("sequence = %q want %q", result.Sequence, want)
		}
	})

	t.Run("reserved lines and cursor offset", func(t *testing.T) {
		SetCellDimensions(CellDimensions{WidthPx: 9, HeightPx: 18})
		maxWidth := 60
		image := NewImageComponent("AAAA", "image/png", ImageTheme{FallbackColor: func(value string) string { return value }},
			ImageOptions{MaxWidthCells: &maxWidth}, &ImageDimensions{WidthPx: 615, HeightPx: 86})
		lines := image.Render(62)
		wantLast := "\x1b[4A\x1b]1337;File=inline=1;size=3;width=60;height=auto:AAAA\x07"
		if len(lines) != 5 || lines[0] != "" || lines[1] != "" || lines[2] != "" || lines[3] != "" || lines[4] != wantLast {
			t.Fatalf("lines = %q", lines)
		}
	})
}

func TestImageFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	t.Run("shortens home paths without hyperlinks", func(t *testing.T) {
		withImageCapabilities(t, "", false)
		absolute := filepath.Join(home, ".pi", "agent", "shot.png")
		result := ImageFallback("image/png", &ImageDimensions{WidthPx: 1280, HeightPx: 720}, absolute)
		if result != "[Image: ~/.pi/agent/shot.png [image/png] 1280x720]" {
			t.Fatalf("fallback = %q", result)
		}
	})

	t.Run("wraps absolute paths in OSC 8 when hyperlinks are enabled", func(t *testing.T) {
		withImageCapabilities(t, "", true)
		absolute := filepath.Join(home, ".pi", "agent", "shot.png")
		result := ImageFallback("image/png", &ImageDimensions{WidthPx: 10, HeightPx: 10}, absolute)
		if !strings.Contains(result, "\x1b]8;;file://") {
			t.Fatalf("fallback = %q", result)
		}
		visible := osc8StripPattern.ReplaceAllString(result, "")
		if visible != "[Image: ~/.pi/agent/shot.png [image/png] 10x10]" {
			t.Fatalf("visible = %q", visible)
		}
	})

	t.Run("leaves bare basenames unlinked", func(t *testing.T) {
		withImageCapabilities(t, "", true)
		result := ImageFallback("image/png", &ImageDimensions{WidthPx: 1, HeightPx: 1}, "clankolas.png")
		if result != "[Image: clankolas.png [image/png] 1x1]" || strings.Contains(result, "\x1b]8;") {
			t.Fatalf("fallback = %q", result)
		}
	})

	t.Run("omits the filename segment when absent", func(t *testing.T) {
		withImageCapabilities(t, "", false)
		if got := ImageFallback("image/png", &ImageDimensions{WidthPx: 8, HeightPx: 6}, ""); got != "[Image: [image/png] 8x6]" {
			t.Fatalf("fallback = %q", got)
		}
	})
}

func TestHyperlinkSequence(t *testing.T) {
	if got := Hyperlink("click me", "https://example.com"); got != "\x1b]8;;https://example.com\x1b\\click me\x1b]8;;\x1b\\" {
		t.Fatalf("hyperlink = %q", got)
	}
}

func TestImageTranscoding(t *testing.T) {
	jpeg := base64.StdEncoding.EncodeToString([]byte("jpeg"))
	pngBytes, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAACgAAAAK")
	if err != nil {
		t.Fatal(err)
	}
	png := base64.StdEncoding.EncodeToString(pngBytes)
	var calls []string
	render := func(data, mimeType string) []string {
		return NewImageComponent(data, mimeType, ImageTheme{FallbackColor: func(value string) string { return value }}, ImageOptions{}, &ImageDimensions{WidthPx: 20, HeightPx: 20}).Render(20)
	}

	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	t.Cleanup(func() { SetImageTranscoder(nil) })

	t.Run("sends converted PNG data sized from the PNG", func(t *testing.T) {
		SetImageTranscoder(func(data, mimeType string) (string, bool) {
			calls = append(calls, data)
			if data == jpeg {
				return png, true
			}
			return "", false
		})
		lines := render(jpeg, "image/jpeg")
		if !strings.Contains(lines[0], "f=100") || !strings.Contains(lines[0], ";"+png+"\x1b\\") {
			t.Fatalf("first line = %q", lines[0])
		}
		if len(lines) != 5 {
			t.Fatalf("lines = %d", len(lines))
		}
	})

	t.Run("renders a fallback until a working transcoder is registered", func(t *testing.T) {
		SetImageTranscoder(nil)
		image := NewImageComponent(jpeg, "image/jpeg", ImageTheme{FallbackColor: func(value string) string { return value }}, ImageOptions{}, nil)
		if !strings.HasPrefix(image.Render(80)[0], "[Image: [image/jpeg]") {
			t.Fatalf("fallback = %q", image.Render(80)[0])
		}
		SetImageTranscoder(func(data, mimeType string) (string, bool) { return "", false })
		image.Invalidate()
		if !strings.HasPrefix(image.Render(80)[0], "[Image: [image/jpeg]") {
			t.Fatalf("fallback = %q", image.Render(80)[0])
		}
		SetImageTranscoder(func(data, mimeType string) (string, bool) { return png, true })
		image.Invalidate()
		if !strings.Contains(image.Render(80)[0], "\x1b_G") {
			t.Fatalf("expected kitty sequence: %q", image.Render(80)[0])
		}
	})

	t.Run("converts each image once", func(t *testing.T) {
		calls = nil
		SetImageTranscoder(func(data, mimeType string) (string, bool) {
			calls = append(calls, data)
			if data == jpeg {
				return png, true
			}
			return "", false
		})
		image := NewImageComponent(jpeg, "image/jpeg", ImageTheme{FallbackColor: func(value string) string { return value }}, ImageOptions{}, nil)
		image.Render(80)
		render(jpeg, "image/jpeg") // New instance hits the shared cache.
		for index := range 40 {
			render("other-"+strconv.Itoa(index), "image/jpeg")
		}
		image.Invalidate()
		image.Render(40) // The instance keeps its own PNG.
		count := 0
		for _, call := range calls {
			if call == jpeg {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("transcoder calls for the jpeg = %d", count)
		}
	})

	t.Run("does not convert PNG data or iTerm2 output", func(t *testing.T) {
		calls = nil
		SetImageTranscoder(func(data, mimeType string) (string, bool) {
			calls = append(calls, data)
			return "", false
		})
		if !strings.Contains(render(png, "image/png")[0], ";"+png+"\x1b\\") {
			t.Fatal("png data should not be converted")
		}
		SetTerminalCapabilities(TerminalCapabilities{Images: ImageProtocolITerm2, TrueColor: true, Hyperlinks: true})
		lines := render(jpeg, "image/jpeg")
		if !strings.HasSuffix(lines[len(lines)-1], ":"+jpeg+"\x07") {
			t.Fatalf("iterm2 line = %q", lines[len(lines)-1])
		}
		if len(calls) != 0 {
			t.Fatalf("transcoder calls = %v", calls)
		}
	})
}

func TestGetImageDimensionsFormats(t *testing.T) {
	// PNG 40x10 (signature + IHDR), JPEG SOF0, GIF89a, WebP VP8X.
	pngData := mustBase64(t, "89504e470d0a1a0a0000000d49484452000000280000000a")
	if dims, ok := GetImageDimensions(pngData, "image/png"); !ok || dims != (ImageDimensions{WidthPx: 40, HeightPx: 10}) {
		t.Fatalf("png = %+v ok = %v", dims, ok)
	}
	gif := append([]byte("GIF89a"), 0x20, 0x00, 0x10, 0x00)
	if dims, ok := GetImageDimensions(base64.StdEncoding.EncodeToString(gif), "image/gif"); !ok || dims != (ImageDimensions{WidthPx: 32, HeightPx: 16}) {
		t.Fatalf("gif = %+v ok = %v", dims, ok)
	}
	if _, ok := GetImageDimensions(pngData, "image/jpeg"); ok {
		t.Fatal("png data decoded as jpeg")
	}
}

// Reference: pi v1.11.0 968e93846 packages/tui/src/terminal-image.ts
// getGifDimensions and getWebpDimensions compare signatures with
// Buffer.toString("ascii"), which clears each byte's high bit (0x80). The port
// compared the raw bytes, so a signature whose bytes carry 0x80 matched in the
// reference and failed here.
func TestImageDimensionsDecodeSignaturesLikeNodeASCII(t *testing.T) {
	gif := append([]byte{0xC7, 0xC9, 0xC6, 0xB8, 0xB7, 0xE1}, 10, 0, 20, 0)
	if dims, ok := GetGifDimensions(base64.StdEncoding.EncodeToString(gif)); !ok || dims != (ImageDimensions{WidthPx: 10, HeightPx: 20}) {
		t.Fatalf("high-bit GIF signature = %+v ok = %v, want 10x20", dims, ok)
	}
	webp := make([]byte, 30)
	copy(webp, []byte{0xD2, 0xC9, 0xC6, 0xC6})
	copy(webp[8:], []byte{0xD7, 0xC5, 0xC2, 0xD0})
	copy(webp[12:], []byte{0xD6, 0xD0, 0xB8, 0xD8})
	webp[24], webp[27] = 2, 3
	if dims, ok := GetWebpDimensions(base64.StdEncoding.EncodeToString(webp)); !ok || dims != (ImageDimensions{WidthPx: 3, HeightPx: 4}) {
		t.Fatalf("high-bit WebP signature = %+v ok = %v, want 3x4", dims, ok)
	}
}

func mustBase64(t *testing.T, hexPayload string) string {
	t.Helper()
	buffer, err := hex.DecodeString(hexPayload)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buffer)
}

type recordingTerminalWriter struct{ data strings.Builder }

func (w *recordingTerminalWriter) Write(text string) { w.data.WriteString(text) }

func TestParseCellSizeResponse(t *testing.T) {
	size, ok := ParseCellSizeResponse("\x1b[6;36;18t")
	if !ok || size != (CellDimensions{WidthPx: 18, HeightPx: 36}) {
		t.Fatalf("size = %+v ok = %v", size, ok)
	}
	for _, invalid := range []string{"plain", "\x1b[6;36t", "\x1b[8;1;1t"} {
		if _, ok := ParseCellSizeResponse(invalid); ok {
			t.Fatalf("%q parsed as a cell-size reply", invalid)
		}
	}
	// A zero dimension still parses (the reply is consumed); the renderer path
	// refuses to apply it.
	if size, ok := ParseCellSizeResponse("\x1b[6;0;18t"); !ok || size.HeightPx != 0 {
		t.Fatalf("zero reply = %+v ok = %v", size, ok)
	}
}

func TestQueryCellSizeOnlyWhenImagesAreSupported(t *testing.T) {
	previous := GetTerminalCapabilities()
	t.Cleanup(func() { SetTerminalCapabilities(previous) })
	queries := &terminalQueries{}
	writer := &recordingTerminalWriter{}
	SetTerminalCapabilities(TerminalCapabilities{})
	queries.QueryCellSize(writer)
	if writer.data.String() != "" {
		t.Fatalf("query without images = %q", writer.data.String())
	}
	SetTerminalCapabilities(TerminalCapabilities{Images: ImageProtocolKitty})
	queries.QueryCellSize(writer)
	if writer.data.String() != "\x1b[16t" {
		t.Fatalf("query = %q", writer.data.String())
	}
}

// pi v1.5.0 terminal-image.ts tracks the tallest registered image so layout can
// bound its backward search for an image line above the viewport.
func TestMaxKittyImageRows(t *testing.T) {
	before := MaxKittyImageRows()
	RegisterKittyImageMetadata(KittyImageMetadata{ImageID: 910001, Rows: before + 3})
	if got := MaxKittyImageRows(); got != before+3 {
		t.Fatalf("max rows = %d, want %d", got, before+3)
	}
	RegisterKittyImageMetadata(KittyImageMetadata{ImageID: 910002, Rows: 1})
	if got := MaxKittyImageRows(); got != before+3 {
		t.Fatalf("a shorter image lowered the maximum to %d", got)
	}
}

// Reference: pi v1.5.2 (b4afdddf) tui/src/terminal-image.ts encodeITerm2 writes
// `size=${Buffer.byteLength(base64Data, "base64")}`. Node's base64_decoded_size
// counts six bits per character and only the last one or two `=` as padding, so
// an unpadded, line-wrapped or even invalid payload still reports a length; the
// port decoded the data instead, which failed on all of those and wrote
// `size=0`.
func TestIterm2SizeMatchesNodeBase64ByteLength(t *testing.T) {
	for _, testCase := range []struct {
		data string
		size int
	}{
		{"", 0},
		{"=", 0},
		{"A", 0},
		{"AB", 1},
		{"ABC", 2},
		{"YWJj", 3},
		{"YWJjZA", 4},
		{"YWJjZA==", 4},
		{"YWJj\nZA", 5},
		{"YW Jj", 3},
		{"YWJj-_", 4},
		{"!!!!", 3},
		{"YQ===", 2},
		{"YWJj====", 4},
		// Buffer.byteLength counts UTF-16 code units rather than UTF-8 bytes.
		{"é", 0},
		{"é=", 0},
		{"é==", 0},
		{"😀", 1},
		{"😀=", 1},
		{"éA", 1},
	} {
		sequence := EncodeITerm2(testCase.data, Iterm2EncodeOptions{})
		want := "\x1b]1337;File=inline=1;size=" + strconv.Itoa(testCase.size) + ":" + testCase.data + "\x07"
		if sequence != want {
			t.Errorf("%q: got %q, want %q", testCase.data, sequence, want)
		}
	}
}

// Reference: pi v1.5.2 components/image.ts renders an unconfigured image with
// `Math.max(1, Math.min(width - 2, this.options.maxWidthCells ?? 60))`, so the
// component's own default caps it at 60 cells. Only the app passes a width,
// but the component API must match.
func TestImageComponentDefaultsToSixtyCells(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	image := NewImageComponent("AAAA", "image/png", ImageTheme{FallbackColor: func(value string) string { return value }},
		ImageOptions{}, &ImageDimensions{WidthPx: 1000, HeightPx: 1000})
	lines := image.Render(200)
	if len(lines) != 60 || !strings.Contains(lines[0], ",c=60,r=60") {
		t.Fatalf("lines = %d %q, want the 60-cell default", len(lines), lines[0])
	}
}

// TestImageDimensionsDecodeLikeBufferFrom covers decodeBase64. The reference's
// dimension readers use `Buffer.from(data, "base64")`, which ignores characters
// outside the alphabet, accepts the URL-safe `-` and `_`, needs no padding and
// stops at a pad character. encoding/base64's StdEncoding rejects all of that, so
// an image from a URL-safe or unpadded producer measured as 0x0 and fell back to
// the placeholder cell size.
func TestImageDimensionsDecodeLikeBufferFrom(t *testing.T) {
	// A 1x1 PNG, 70 bytes decoded.
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	for _, testCase := range []struct{ name, data string }{
		{"standard", png},
		{"unpadded", png[:len(png)-2]},
		{"whitespace inside", png[:10] + "\n" + png[10:]},
		{"url-safe", "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg-_-"},
		{"trailing after pad", png + "ignored"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			dimensions, ok := GetPngDimensions(testCase.data)
			if !ok || dimensions != (ImageDimensions{WidthPx: 1, HeightPx: 1}) {
				t.Fatalf("GetPngDimensions = %+v, %v; want 1x1 like Buffer.from", dimensions, ok)
			}
		})
	}
	// A malformed payload is still refused rather than panicking.
	if _, ok := GetPngDimensions("!!!"); ok {
		t.Fatal("a non-image payload must not report dimensions")
	}

	// D830: Node writes each UTF-16 code unit's LOW 8 BITS as the base64 byte, so
	// a non-ASCII code unit is not simply "outside the alphabet". U+0100 (Ā) has
	// low byte 0x00, so it is skipped like any other invalid byte, but U+013D (Ľ)
	// has low byte 0x3D, which is the padding character and therefore STOPS the
	// decode. Sweeping U+0020-U+FFFF confirmed the low-byte rule on 47,088
	// characters with 0 mismatches. pier skipped every non-ASCII rune, so it read
	// past a code unit the reference treats as padding.
	pngWithPadLowByte := "iVBORw0KGgoAAAANSUhEUgĽGAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	if dimensions, ok := GetPngDimensions(pngWithPadLowByte); ok {
		t.Fatalf("GetPngDimensions = %+v, %v; U+013D is a pad byte and must stop the decode", dimensions, ok)
	}
	// A non-ASCII code unit whose low byte is an ordinary base64 character is
	// skipped, so the padding still arrives and the image still measures.
	// U+0100 inserted after the 12th character: its low byte is 0x00, a skip.
	pngWithSkippedHighRune := "iVBORw0KGgoAĀAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="
	if dimensions, ok := GetPngDimensions(pngWithSkippedHighRune); !ok || dimensions.WidthPx != 1 {
		t.Fatalf("GetPngDimensions = %+v, %v; a skipped low byte 0x00 must not break the read", dimensions, ok)
	}
}

// pathToFileURL must reproduce Node's pathToFileURL (terminal-image.ts:838):
// it percent-encodes `~` and normalizes dot segments. The port appended the
// escaped path to a bare "file://", so a home-prefixed or `..`-containing path
// produced a link Node never produces (D721).
func TestPathToFileURLMatchesNode(t *testing.T) {
	cases := []struct{ path, want string }{
		{"/a/b.png", "file:///a/b.png"},
		{"/a b.png", "file:///a%20b.png"},
		{"/a%b.png", "file:///a%25b.png"},
		{"/a#b.png", "file:///a%23b.png"},
		{"/a?b.png", "file:///a%3Fb.png"},
		{"/\u00e9.png", "file:///%C3%A9.png"},
		{"/", "file:///"},
		// `~` is percent-encoded by Node, never left literal.
		{"/~", "file:///%7E"},
		{"/~user/x.png", "file:///%7Euser/x.png"},
		{"/~x", "file:///%7Ex"},
		// Dot segments collapse against the filesystem root.
		{"/a/b/../c.png", "file:///a/c.png"},
		{"/a/./b", "file:///a/b"},
		{"/a//b", "file:///a/b"},
		{"/a/b/.", "file:///a/b"},
		{"/a/b/", "file:///a/b/"},
		{"/a/..", "file:///"},
		{"/x/y/../../z", "file:///z"},
	}
	for _, c := range cases {
		if got := pathToFileURL(c.path); got != c.want {
			t.Fatalf("pathToFileURL(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/terminal-image.ts renderImage uses
// `options.maxWidthCells ?? 80`, so an explicit 0 reaches calculateImageCellSize
// and clamps to one cell; the Go zero value meant omitted, so a caller asking
// for 0 silently got the 80-column default.
func TestRenderImageExplicitZeroMaxWidthMatchesUpstream(t *testing.T) {
	withImageCapabilities(t, ImageProtocolKitty, true)
	SetCellDimensions(CellDimensions{WidthPx: 10, HeightPx: 10})
	result, ok := RenderImage("AAAA", ImageDimensions{WidthPx: 100, HeightPx: 100}, ImageRenderOptions{
		MaxWidthCells: 0, HasMaxWidthCells: true,
	})
	if !ok {
		t.Fatal("renderImage failed")
	}
	if result.Columns != 1 || result.Rows != 1 || result.Sequence != "\x1b_Ga=T,f=100,q=2,c=1,r=1;AAAA\x1b\\" {
		t.Fatalf("result = %+v, want one cell clamped from explicit zero max width", result)
	}
}

// pi v1.10.0 23b38e60d packages/tui/src/terminal-image.ts encodeKitty emits
// columns/rows/imageId only when truthy and encodeITerm2 emits name only when
// truthy, so explicit zero or empty optional values are omitted. The Go
// Has flags emitted them instead.
func TestImageEncodersOmitFalsyOptionalParameters(t *testing.T) {
	kitty := EncodeKitty("AAAA", KittyEncodeOptions{
		Columns: 0, HasColumns: true, Rows: 0, HasRows: true, ImageID: 0, HasImageID: true,
	})
	if want := "\x1b_Ga=T,f=100,q=2;AAAA\x1b\\"; kitty != want {
		t.Fatalf("kitty = %q, want %q", kitty, want)
	}
	iterm := EncodeITerm2("AAAA", Iterm2EncodeOptions{Name: "", HasName: true})
	if want := "\x1b]1337;File=inline=1;size=3:AAAA\x07"; iterm != want {
		t.Fatalf("iterm = %q, want %q", iterm, want)
	}
}

// pi v1.10.0 (23b38e60d) packages/tui/src/terminal-image.ts
// getImageLineExtent reports the cells a Kitty/iTerm2 line draws over and
// stripImageSequences removes the escapes while keeping surrounding text.
func TestImageLineExtentAndStripSequences(t *testing.T) {
	kittyLine := "ab\x1b_Gi=7,c=3,r=2;AAAA\x1b\\cd"
	extent, ok := GetImageLineExtent(kittyLine)
	if want := (ImageLineExtent{FirstRow: 0, LastRow: 1, StartCol: 2, EndCol: 5}); !ok || extent != want {
		t.Fatalf("kitty extent = %+v, ok=%v; want %+v", extent, ok, want)
	}
	if got := StripImageSequences(kittyLine); got != "abcd" {
		t.Fatalf("strip kitty = %q, want abcd", got)
	}

	RegisterKittyImageMetadata(KittyImageMetadata{ImageID: 424242, Columns: 4, Rows: 2, WidthPx: 40, HeightPx: 20})
	registered := "\x1b_Gi=424242,r=2;AAAA\x1b\\"
	if extent, ok := GetImageLineExtent(registered); !ok || extent.EndCol != 4 || extent.LastRow != 1 {
		t.Fatalf("registered kitty extent = %+v, ok=%v; want width 4 rows 2", extent, ok)
	}
	maxValue := int(^uint(0) >> 1)
	unknown := "x\x1b_Gi=424243,r=1;AAAA\x1b\\"
	if extent, ok := GetImageLineExtent(unknown); !ok || extent.StartCol != 1 || extent.EndCol != maxValue {
		t.Fatalf("unknown-width kitty extent = %+v, ok=%v; want unbounded end", extent, ok)
	}

	itermLine := "ab\x1b[4A\x1b]1337;File=inline=1;width=10:AAAA\x07cd"
	extent, ok = GetImageLineExtent(itermLine)
	if want := (ImageLineExtent{FirstRow: -4, LastRow: 0, StartCol: 2, EndCol: 12}); !ok || extent != want {
		t.Fatalf("iterm extent = %+v, ok=%v; want %+v", extent, ok, want)
	}
	if got := StripImageSequences(itermLine); got != "abcd" {
		t.Fatalf("strip iterm = %q, want abcd", got)
	}
	itermAuto := "x\x1b]1337;File=inline=1;width=auto:AAAA\x07"
	if extent, ok := GetImageLineExtent(itermAuto); !ok || extent.FirstRow != 0 || extent.StartCol != 1 || extent.EndCol != maxValue {
		t.Fatalf("auto-width iterm extent = %+v, ok=%v; want unbounded end", extent, ok)
	}
	if _, ok := GetImageLineExtent("plain"); ok {
		t.Fatal("plain text reported an image extent")
	}
}
