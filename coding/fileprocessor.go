package coding

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"strings"
	"unicode/utf16"

	_ "golang.org/x/image/webp"

	"github.com/dat267/pier/ai"
)

// Port of cli/file-processor.ts and the resizable-image contract in
// utils/image-resize-core.ts.

// ImageResizeOptions bound an inline image.
type ImageResizeOptions struct {
	MaxWidth    int
	MaxHeight   int
	MaxBytes    int64
	JPEGQuality int
}

// DefaultImageResizeOptions are the upstream resize defaults.
var DefaultImageResizeOptions = ImageResizeOptions{
	MaxWidth:    2000,
	MaxHeight:   2000,
	MaxBytes:    4_718_592, // 4.5 MiB of base64 payload, below Anthropic's 5MB limit
	JPEGQuality: 80,
}

// ResizedImage is one prepared inline image.
type ResizedImage struct {
	Data           string // base64
	MimeType       string
	OriginalWidth  int
	OriginalHeight int
	Width          int
	Height         int
	WasResized     bool
}

// FormatDimensionNote describes a resized image (upstream formatDimensionNote).
func FormatDimensionNote(result *ResizedImage) string {
	if result == nil || !result.WasResized {
		return ""
	}
	scale := float64(result.OriginalWidth) / float64(result.Width)
	return fmt.Sprintf("[Image: original %dx%d, displayed at %dx%d. Multiply coordinates by %s to map to original image.]",
		result.OriginalWidth, result.OriginalHeight, result.Width, result.Height, ai.JSNumberToFixed(scale, 2))
}

// ProcessImageOptions configure ProcessImage.
type ProcessImageOptions struct {
	// AutoResizeImages defaults to true.
	AutoResizeImages *bool
	ResizeOptions    *ImageResizeOptions
}

// ProcessImageResult is either a prepared image or an omission message.
type ProcessImageResult struct {
	OK       bool
	Data     string
	MimeType string
	Hints    []string
	Message  string
}

// imageBytesConverter converts an unsupported image format to PNG, reporting
// whether the conversion succeeded.
//
// D408: upstream converts through Photon (Rust/WASM), which also handles formats
// the Go port cannot decode (notably BMP). The Go port decodes what image/png,
// image/jpeg, image/gif, and golang.org/x/image/webp provide and reports failure
// otherwise.
type imageBytesConverter func(bytes []byte) ([]byte, bool)

var convertImageBytesToPNG imageBytesConverter = func([]byte) ([]byte, bool) {
	return nil, false
}

// ProcessImage normalizes and (optionally) resizes one inline image
// (upstream processImage).
//
// D408: oversize images are resized with a pure-Go bilinear resampler rather than
// Photon's Lanczos3 (Rust/WASM, which the port does not have), and re-encoding
// produces PNG or JPEG.
//
// A type the port cannot decode is omitted regardless of autoResizeImages: the
// reference normalises BEFORE that branch too (image-process.ts:78-84), so a
// format Photon converts (bmp) has no "pass through unchanged" path here — pier's
// normaliseImage reports failure and no bytes reach the resize or the pass-through
// return. The sniffer still names image/bmp, so the two disagree by design: it
// reports what the file IS, not what the port can inline. Every OTHER type the
// sniffer accepts (png, jpeg, gif, webp) decodes, so an image that already fits
// passes through byte-identically.
func ProcessImage(bytes []byte, mimeType string, options *ProcessImageOptions) ProcessImageResult {
	autoResize := true
	if options != nil && options.AutoResizeImages != nil {
		autoResize = *options.AutoResizeImages
	}
	resizeOptions := DefaultImageResizeOptions
	if options != nil && options.ResizeOptions != nil {
		resizeOptions = *options.ResizeOptions
	}

	normalizedBytes, normalizedMime, convertedFrom, ok := normalizeImage(bytes, mimeType)
	if !ok {
		return ProcessImageResult{Message: "[Image omitted: could not be converted to a supported inline image format.]"}
	}

	if autoResize {
		resized := resizeInlineImage(normalizedBytes, normalizedMime, resizeOptions)
		if resized == nil {
			return ProcessImageResult{Message: "[Image omitted: could not be resized below the inline image size limit.]"}
		}
		var hints []string
		if hint := conversionHint(convertedFrom, resized.MimeType); hint != "" {
			hints = append(hints, hint)
		}
		if note := FormatDimensionNote(resized); note != "" {
			hints = append(hints, note)
		}
		return ProcessImageResult{OK: true, Data: resized.Data, MimeType: resized.MimeType, Hints: hints}
	}

	var hints []string
	if hint := conversionHint(convertedFrom, normalizedMime); hint != "" {
		hints = append(hints, hint)
	}
	return ProcessImageResult{
		OK:       true,
		Data:     base64.StdEncoding.EncodeToString(normalizedBytes),
		MimeType: normalizedMime,
		Hints:    hints,
	}
}

func baseMimeType(mimeType string) string {
	if index := strings.Index(mimeType, ";"); index != -1 {
		mimeType = mimeType[:index]
	}
	// image-process.ts:30 uses String.prototype.trim, which strips U+FEFF and
	// keeps U+0085; strings.TrimSpace is the other way round in both (D838).
	return ai.JSLower(ai.JSTrim(mimeType))
}

func normalizeSupportedImageMimeType(mimeType string) string {
	switch baseMimeType(mimeType) {
	case "image/png":
		return "image/png"
	case "image/jpeg", "image/jpg":
		return "image/jpeg"
	case "image/gif":
		return "image/gif"
	case "image/webp":
		return "image/webp"
	default:
		return ""
	}
}

func normalizeImage(bytes []byte, mimeType string) ([]byte, string, string, bool) {
	if normalized := normalizeSupportedImageMimeType(mimeType); normalized != "" {
		return bytes, normalized, "", true
	}
	pngBytes, ok := convertImageBytesToPNG(bytes)
	if !ok {
		return nil, "", "", false
	}
	return pngBytes, "image/png", baseMimeType(mimeType), true
}

func conversionHint(from, to string) string {
	if from == "" || from == to {
		return ""
	}
	return fmt.Sprintf("[Image converted from %s to %s.]", from, to)
}

// maxInlineImagePixels bounds the canvas a decoder may allocate from an
// untrusted header (D408). A 74-byte PNG can declare a 30000x30000 canvas,
// which Go allocates as 3.4 GiB before it discovers the pixel data is missing,
// and a larger one kills the process with a fatal out-of-memory instead of
// reaching the omission message.
const maxInlineImagePixels = 100_000_000

// DecodeImageBase64 decodes an image payload the way
// Buffer.from(data, "base64") does, which every upstream image path uses:
// utils/tool-result-images.ts normalizeToolResultImages and
// core/agent-session.ts _normalizePromptImages both decode with it before
// processImage.
//
// Node ignores characters outside the base64 alphabet, accepts either alphabet
// (standard and URL-safe mix freely), needs no padding, and stops at the first
// pad character. encoding/json's decoder rejects all of that, so a tool that
// emitted unpadded or URL-safe base64 used to skip normalization entirely and
// reach the provider at full size (M290).
//
// Node reads UTF-16 code units and truncates each to its low byte, so a
// non-ASCII character is not simply dropped: U+0141 ("Ł") contributes 0x41, the
// letter A, and grows the payload (D586). The port iterates the same code units
// rather than the UTF-8 bytes, which for U+0141 would have been C5 81.
func DecodeImageBase64(data string) ([]byte, bool) {
	normalized := make([]byte, 0, len(data))
	add := func(character byte) (stop bool) {
		switch {
		case character >= 'A' && character <= 'Z',
			character >= 'a' && character <= 'z',
			character >= '0' && character <= '9',
			character == '+', character == '/':
			normalized = append(normalized, character)
		case character == '-' || character == '_':
			// Node maps the URL-safe alphabet onto the standard one.
			normalized = append(normalized, base64URLAlphabet[character])
		case character == '=':
			// Padding ends the payload: Node ignores everything after it.
			return true
		}
		// Every other byte (whitespace, punctuation) is ignored.
		return false
	}
	for _, unit := range utf16.Encode([]rune(data)) {
		if add(byte(unit)) {
			return decodeNormalizedBase64(normalized)
		}
	}
	return decodeNormalizedBase64(normalized)
}

// base64URLAlphabet maps Node's URL-safe characters onto the standard ones.
var base64URLAlphabet = map[byte]byte{'-': '+', '_': '/'}

// decodeNormalizedBase64 decodes the cleaned alphabet, taking only the whole
// 3-byte groups a prefix can carry (Node drops a lone trailing character).
func decodeNormalizedBase64(normalized []byte) ([]byte, bool) {
	usable := len(normalized) - len(normalized)%4
	decoded := make([]byte, 0, usable/4*3)
	for group := 0; group < usable; group += 4 {
		var value uint32
		for _, character := range normalized[group : group+4] {
			bits := strings.IndexByte(base64StandardAlphabet, character)
			if bits < 0 {
				return nil, false
			}
			value = value<<6 | uint32(bits)
		}
		decoded = append(decoded, byte(value>>16), byte(value>>8), byte(value))
	}
	// A trailing partial group still carries whole bytes.
	if remainder := len(normalized) % 4; remainder > 1 {
		var value uint32
		for _, character := range normalized[usable:] {
			bits := strings.IndexByte(base64StandardAlphabet, character)
			if bits < 0 {
				return nil, false
			}
			value = value<<6 | uint32(bits)
		}
		value <<= 6 * (4 - remainder)
		decoded = append(decoded, byte(value>>16))
		if remainder == 3 {
			decoded = append(decoded, byte(value>>8))
		}
	}
	return decoded, true
}

const base64StandardAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

// decodeInlineImage contains decoder panics like upstream's Photon try/catch.
// In particular, Go decoders can panic on unallocatable image dimensions.
func decodeInlineImage(data []byte) (source image.Image, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			source = nil
			err = fmt.Errorf("image decoding failed: %v", recovered)
		}
	}()
	// DecodeConfig reads the header only, so the canvas is bounded before any
	// decoder allocates it (D408).
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if config.Width <= 0 || config.Height <= 0 ||
		int64(config.Width)*int64(config.Height) > maxInlineImagePixels {
		return nil, fmt.Errorf("image canvas %dx%d exceeds the %d-pixel inline limit",
			config.Width, config.Height, maxInlineImagePixels)
	}
	source, _, err = image.Decode(bytes.NewReader(data))
	return source, err
}

// resizeInlineImage returns the encoded image, or nil when it cannot be fitted.
//
// The strategy is upstream resizeImageInProcess's: fit to the max dimensions,
// prefer the first candidate below maxBytes in the order PNG-then-JPEG, and when
// nothing fits reduce both dimensions by 0.75 until 1x1. The resampling is
// bilinear rather than upstream's Lanczos3 (D408: Photon is Rust/WASM and the port
// has no equivalent), and re-encoding always produces PNG or JPEG, as upstream's
// candidate list does.
func resizeInlineImage(data []byte, mimeType string, options ImageResizeOptions) *ResizedImage {
	inputBase64Size := int64(len(data)+2) / 3 * 4

	source, err := decodeInlineImage(data)
	if err != nil {
		return nil
	}
	// EXIF orientation is applied before measuring and scaling (upstream
	// applyExifOrientation); the pass-through still returns the original bytes,
	// which keep their orientation metadata.
	source = ApplyExifOrientation(source, ExifOrientation(data))
	bounds := source.Bounds()
	originalWidth, originalHeight := bounds.Dx(), bounds.Dy()

	// Already within every limit: pass the original bytes through, exactly like
	// upstream's early return.
	if originalWidth <= options.MaxWidth && originalHeight <= options.MaxHeight && inputBase64Size < options.MaxBytes {
		return &ResizedImage{
			Data:           base64.StdEncoding.EncodeToString(data),
			MimeType:       mimeType,
			OriginalWidth:  originalWidth,
			OriginalHeight: originalHeight,
			Width:          originalWidth,
			Height:         originalHeight,
			WasResized:     false,
		}
	}

	width, height := inlineImageTargetSize(originalWidth, originalHeight, options)
	if width <= 0 || height <= 0 {
		return nil
	}
	for {
		scaled := scaleImageBilinear(source, width, height)
		for _, candidate := range encodeImageCandidates(scaled, options.JPEGQuality) {
			if candidate.EncodedSize < options.MaxBytes {
				return &ResizedImage{
					Data:           candidate.Data,
					MimeType:       candidate.MimeType,
					OriginalWidth:  originalWidth,
					OriginalHeight: originalHeight,
					Width:          width,
					Height:         height,
					WasResized:     true,
				}
			}
		}
		if width == 1 && height == 1 {
			break
		}
		nextWidth := 1
		if width != 1 {
			nextWidth = max(1, int(math.Floor(float64(width)*0.75)))
		}
		nextHeight := 1
		if height != 1 {
			nextHeight = max(1, int(math.Floor(float64(height)*0.75)))
		}
		if nextWidth == width && nextHeight == height {
			break
		}
		width, height = nextWidth, nextHeight
	}
	return nil
}

// inlineImageTargetSize fits the image inside the max dimensions, keeping the
// aspect ratio with upstream's rounding.
func inlineImageTargetSize(width, height int, options ImageResizeOptions) (int, int) {
	if width > options.MaxWidth {
		height = int(math.Round(float64(height) * float64(options.MaxWidth) / float64(width)))
		width = options.MaxWidth
	}
	if height > options.MaxHeight {
		width = int(math.Round(float64(width) * float64(options.MaxHeight) / float64(height)))
		height = options.MaxHeight
	}
	return width, height
}

// jpegQualitySteps is upstream's candidate list: the configured quality first,
// then the falling steps, with duplicates dropped in order.
func jpegQualitySteps(configured int) []int {
	steps := make([]int, 0, 5)
	seen := map[int]bool{}
	for _, quality := range []int{configured, 85, 70, 55, 40} {
		if seen[quality] {
			continue
		}
		seen[quality] = true
		steps = append(steps, quality)
	}
	return steps
}

// encodedImageCandidate is one encoded form of the scaled image.
type encodedImageCandidate struct {
	Data        string
	EncodedSize int64
	MimeType    string
}

func newEncodedImageCandidate(data []byte, mimeType string) encodedImageCandidate {
	encoded := base64.StdEncoding.EncodeToString(data)
	return encodedImageCandidate{Data: encoded, EncodedSize: int64(len(encoded)), MimeType: mimeType}
}

// encodeImageCandidates encodes the scaled image the way upstream tries formats.
// The smaller of PNG and the configured-quality JPEG comes first, then the other,
// then the lower JPEG qualities, so the first candidate below the byte budget
// wins (pi v1.5.0 image-resize-core.ts).
func encodeImageCandidates(img image.Image, jpegQuality int) []encodedImageCandidate {
	var pngCandidate *encodedImageCandidate
	var pngBuffer bytes.Buffer
	if err := png.Encode(&pngBuffer, img); err == nil {
		candidate := newEncodedImageCandidate(pngBuffer.Bytes(), "image/png")
		pngCandidate = &candidate
	}
	var jpegCandidates []encodedImageCandidate
	for _, quality := range jpegQualitySteps(jpegQuality) {
		var jpegBuffer bytes.Buffer
		if err := jpeg.Encode(&jpegBuffer, img, &jpeg.Options{Quality: quality}); err == nil {
			jpegCandidates = append(jpegCandidates, newEncodedImageCandidate(jpegBuffer.Bytes(), "image/jpeg"))
		}
	}
	candidates := make([]encodedImageCandidate, 0, len(jpegCandidates)+1)
	switch {
	case pngCandidate == nil:
		candidates = append(candidates, jpegCandidates...)
	case len(jpegCandidates) == 0:
		candidates = append(candidates, *pngCandidate)
	case jpegCandidates[0].EncodedSize < pngCandidate.EncodedSize:
		candidates = append(candidates, jpegCandidates[0], *pngCandidate)
		candidates = append(candidates, jpegCandidates[1:]...)
	default:
		candidates = append(candidates, *pngCandidate)
		candidates = append(candidates, jpegCandidates...)
	}
	return candidates
}

// scaleImageBilinear resamples to width x height with bilinear interpolation.
// Channel values stay premultiplied, which is what image.RGBA stores, so
// translucent pixels do not bleed toward black at the edges.
func scaleImageBilinear(source image.Image, width, height int) *image.RGBA {
	bounds := source.Bounds()
	sourceWidth, sourceHeight := bounds.Dx(), bounds.Dy()
	destination := image.NewRGBA(image.Rect(0, 0, width, height))
	if sourceWidth <= 0 || sourceHeight <= 0 {
		return destination
	}
	scaleX := float64(sourceWidth) / float64(width)
	scaleY := float64(sourceHeight) / float64(height)
	for y := range height {
		sourceY := (float64(y)+0.5)*scaleY - 0.5
		y0 := int(math.Floor(sourceY))
		weightY := sourceY - float64(y0)
		if y0 < 0 {
			y0, weightY = 0, 0
		}
		y1 := min(y0+1, sourceHeight-1)
		for x := range width {
			sourceX := (float64(x)+0.5)*scaleX - 0.5
			x0 := int(math.Floor(sourceX))
			weightX := sourceX - float64(x0)
			if x0 < 0 {
				x0, weightX = 0, 0
			}
			x1 := min(x0+1, sourceWidth-1)
			r00, g00, b00, a00 := source.At(bounds.Min.X+x0, bounds.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := source.At(bounds.Min.X+x1, bounds.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := source.At(bounds.Min.X+x0, bounds.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := source.At(bounds.Min.X+x1, bounds.Min.Y+y1).RGBA()
			blend := func(v00, v10, v01, v11 uint32) uint32 {
				top := float64(v00) + (float64(v10)-float64(v00))*weightX
				bottom := float64(v01) + (float64(v11)-float64(v01))*weightX
				return uint32(math.Round(top + (bottom-top)*weightY))
			}
			offset := destination.PixOffset(x, y)
			// RGBA() returns 16-bit premultiplied values; RGBA stores 8-bit.
			destination.Pix[offset+0] = uint8(blend(r00, r10, r01, r11) >> 8)
			destination.Pix[offset+1] = uint8(blend(g00, g10, g01, g11) >> 8)
			destination.Pix[offset+2] = uint8(blend(b00, b10, b01, b11) >> 8)
			destination.Pix[offset+3] = uint8(blend(a00, a10, a01, a11) >> 8)
		}
	}
	return destination
}

// ProcessedFiles is the outcome of expanding @file arguments.
type ProcessedFiles struct {
	Text   string
	Images []ai.ImageContent
}

// ProcessFileOptions configure ProcessFileArguments.
type ProcessFileOptions struct {
	// AutoResizeImages defaults to true.
	AutoResizeImages *bool
	// Cwd is the base directory for relative @file paths (default: process cwd).
	Cwd string
}

// ProcessFileArguments expands @file arguments into prompt text and image
// attachments (upstream processFileArguments). Missing files and unreadable
// files are errors; empty files are skipped.
func ProcessFileArguments(fileArgs []string, options *ProcessFileOptions) (ProcessedFiles, error) {
	autoResize := true
	cwd := ""
	if options != nil {
		if options.AutoResizeImages != nil {
			autoResize = *options.AutoResizeImages
		}
		cwd = options.Cwd
	}
	if cwd == "" {
		if workingDir, err := os.Getwd(); err == nil {
			cwd = workingDir
		}
	}

	var text strings.Builder
	var images []ai.ImageContent

	for _, fileArg := range fileArgs {
		absolutePath := ResolvePath(ResolveReadPath(fileArg, cwd), ".", PathInputOptions{})

		info, err := os.Stat(absolutePath)
		if err != nil {
			return ProcessedFiles{}, fmt.Errorf("File not found: %s", absolutePath)
		}
		if info.Size() == 0 {
			continue
		}

		mimeType, err := DetectSupportedImageMimeTypeFromFile(absolutePath)
		if err != nil {
			return ProcessedFiles{}, fmt.Errorf("Could not read file %s: %v", absolutePath, err)
		}

		if mimeType != "" {
			content, err := os.ReadFile(absolutePath)
			if err != nil {
				return ProcessedFiles{}, fmt.Errorf("Could not read file %s: %v", absolutePath, err)
			}
			autoResizeFlag := autoResize
			processed := ProcessImage(content, mimeType, &ProcessImageOptions{AutoResizeImages: &autoResizeFlag})
			if !processed.OK {
				fmt.Fprintf(&text, "<file name=\"%s\">%s</file>\n", absolutePath, processed.Message)
				continue
			}
			images = append(images, ai.ImageContent{Data: processed.Data, MimeType: processed.MimeType})
			if len(processed.Hints) > 0 {
				fmt.Fprintf(&text, "<file name=\"%s\">%s</file>\n", absolutePath, strings.Join(processed.Hints, "\n"))
			} else {
				fmt.Fprintf(&text, "<file name=\"%s\"></file>\n", absolutePath)
			}
			continue
		}

		content, err := os.ReadFile(absolutePath)
		if err != nil {
			return ProcessedFiles{}, fmt.Errorf("Could not read file %s: %v", absolutePath, err)
		}
		fmt.Fprintf(&text, "<file name=\"%s\">\n%s\n</file>\n", absolutePath, StripBom(DecodeUTF8WithReplacement(content)))
	}

	return ProcessedFiles{Text: text.String(), Images: images}, nil
}
