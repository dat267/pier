package coding

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSelectPreferredImageMimeType(t *testing.T) {
	if got := selectPreferredImageMimeType([]string{"text/plain", "image/jpeg", "image/png"}); got != "image/png" {
		t.Fatalf("preference = %q", got)
	}
	if got := selectPreferredImageMimeType([]string{"image/bmp"}); got != "image/bmp" {
		t.Fatalf("fallback image type = %q", got)
	}
	if got := selectPreferredImageMimeType([]string{"text/plain", ""}); got != "" {
		t.Fatalf("non-image = %q", got)
	}
}

func TestExtensionForImageMimeType(t *testing.T) {
	for mimeType, want := range map[string]string{
		"image/png": "png", "image/jpeg": "jpg", "image/webp": "webp", "image/gif": "gif",
		"image/png; charset=binary": "png", "image/bmp": "", "text/plain": "",
	} {
		if got := ExtensionForImageMimeType(mimeType); got != want {
			t.Fatalf("%s: extension = %q want %q", mimeType, got, want)
		}
	}
}

func TestIsWaylandSessionAndWSL(t *testing.T) {
	wayland := func(key string) string {
		switch key {
		case "XDG_SESSION_TYPE":
			return "wayland"
		}
		return ""
	}
	if !IsWaylandSession(wayland) {
		t.Fatal("wayland not detected")
	}
	if IsWaylandSession(func(string) string { return "" }) {
		t.Fatal("false wayland")
	}
	// Each WSL variable alone identifies the environment (D784): upstream's single
	// `utils/wsl.ts` check admits all three, and `WSL_INTEROP` alone was missed.
	for _, variable := range []string{"WSL_DISTRO_NAME", "WSL_INTEROP", "WSLENV"} {
		if !IsWSL(func(key string) string {
			if key == variable {
				return "set"
			}
			return ""
		}, nil) {
			t.Fatalf("env WSL not detected via %s", variable)
		}
	}
	if !IsWSL(func(string) string { return "" }, func(string) ([]byte, error) {
		return []byte("Linux version 5.15.0-microsoft-standard"), nil
	}) {
		t.Fatal("proc WSL not detected")
	}
	if IsWSL(func(string) string { return "" }, func(string) ([]byte, error) {
		return nil, errors.New("missing")
	}) {
		t.Fatal("false WSL")
	}
}

// clipboardImageRunnerStub records the commands and returns scripted output.
type clipboardImageRunnerStub struct {
	calls  []string
	output map[string][]byte
}

func (stub *clipboardImageRunnerStub) run(_ context.Context, command string, args []string, _ int) []byte {
	stub.calls = append(stub.calls, command+" "+strings.Join(args, " "))
	return stub.output[command+" "+strings.Join(args, " ")]
}

func noWSL(string) ([]byte, error) { return []byte("Linux version"), nil }

func TestReadClipboardImageWayland(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{
		"wl-paste --list-types":                  []byte("text/plain\nimage/png\n"),
		"wl-paste --type image/png --no-newline": []byte("PNGBYTES"),
	}}
	env := func(key string) string {
		if key == "WAYLAND_DISPLAY" {
			return "wayland-0"
		}
		return ""
	}
	image, err := readClipboardImageWith(context.Background(), "linux", env, stub.run, noWSL)
	if err != nil || image == nil || string(image.Bytes) != "PNGBYTES" || image.MimeType != "image/png" {
		t.Fatalf("image = %+v err = %v", image, err)
	}
	if len(stub.calls) != 2 {
		t.Fatalf("calls = %v", stub.calls)
	}
}

// An empty Wayland clipboard must not fall through to stale X11 contents.
func TestReadClipboardImageWaylandEmptyDoesNotUseXclip(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{
		"wl-paste --list-types": []byte("text/plain\n"),
	}}
	env := func(key string) string {
		if key == "WAYLAND_DISPLAY" {
			return "wayland-0"
		}
		return ""
	}
	image, err := readClipboardImageWith(context.Background(), "linux", env, stub.run, noWSL)
	if err != nil || image != nil {
		t.Fatalf("image = %+v err = %v", image, err)
	}
	for _, call := range stub.calls {
		if strings.HasPrefix(call, "xclip") {
			t.Fatalf("xclip was consulted: %v", stub.calls)
		}
	}
}

// A missing wl-paste falls through to xclip.
func TestReadClipboardImageFallsBackToXclip(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{
		"xclip -selection clipboard -t TARGETS -o":   []byte("image/png\n"),
		"xclip -selection clipboard -t image/png -o": []byte("XCLIPBYTES"),
	}}
	env := func(key string) string {
		if key == "WAYLAND_DISPLAY" {
			return "wayland-0"
		}
		return ""
	}
	image, err := readClipboardImageWith(context.Background(), "linux", env, stub.run, noWSL)
	if err != nil || image == nil || string(image.Bytes) != "XCLIPBYTES" {
		t.Fatalf("image = %+v err = %v", image, err)
	}
	if !reflect.DeepEqual(stub.calls[:1], []string{"wl-paste --list-types"}) {
		t.Fatalf("calls = %v", stub.calls)
	}
}

// pi v1.10.0 (23b38e60d) utils/clipboard-image.ts readClipboardImage starts
// image undefined, so on Linux without Wayland or WSL it still calls xclip.
// The port skipped xclip unless wl-paste had failed, leaving X11 users with no
// clipboard image.
func TestReadClipboardImageX11UsesXclip(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{
		"xclip -selection clipboard -t TARGETS -o":   []byte("image/png\n"),
		"xclip -selection clipboard -t image/png -o": []byte("XCLIPBYTES"),
	}}
	env := func(key string) string {
		if key == "DISPLAY" {
			return ":0"
		}
		return ""
	}
	image, err := readClipboardImageWith(context.Background(), "linux", env, stub.run, noWSL)
	if err != nil || image == nil || string(image.Bytes) != "XCLIPBYTES" {
		t.Fatalf("image = %+v calls = %v err = %v", image, stub.calls, err)
	}
}

func TestReadClipboardImageTermuxIsSkipped(t *testing.T) {
	stub := &clipboardImageRunnerStub{}
	image, err := readClipboardImageWith(context.Background(), "android", func(key string) string {
		if key == "TERMUX_VERSION" {
			return "0.118"
		}
		return ""
	}, stub.run, noWSL)
	if err != nil || image != nil || len(stub.calls) != 0 {
		t.Fatalf("image = %+v calls = %v", image, stub.calls)
	}
}

func TestWriteClipboardImageTempFile(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	path, err := WriteClipboardImageTempFile(&ClipboardImage{Bytes: []byte("PNG"), MimeType: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, ".jpg") {
		t.Fatalf("path = %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "PNG" {
		t.Fatalf("data = %q err = %v", data, err)
	}
}

func TestReadClipboardFilePathsWayland(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{
		"wl-paste --list-types":                      []byte("text/plain\ntext/uri-list\n"),
		"wl-paste --type text/uri-list --no-newline": []byte("# comment\r\nfile:///home/u/a.png\r\nfile:///home/u/b%20c.txt\r\n"),
	}}
	env := func(key string) string {
		if key == "WAYLAND_DISPLAY" {
			return "wayland-0"
		}
		return ""
	}
	paths, err := readClipboardFilePathsWith(context.Background(), "linux", env, stub.run)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/home/u/a.png", "/home/u/b c.txt"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v want %v", paths, want)
	}
}

func TestReadClipboardFilePathsXclip(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{
		"xclip -selection clipboard -t TARGETS -o":       []byte("TIMESTAMP\ntext/uri-list\n"),
		"xclip -selection clipboard -t text/uri-list -o": []byte("file:///tmp/one.txt"),
	}}
	env := func(key string) string {
		if key == "DISPLAY" {
			return ":0"
		}
		return ""
	}
	paths, err := readClipboardFilePathsWith(context.Background(), "linux", env, stub.run)
	if err != nil || !reflect.DeepEqual(paths, []string{"/tmp/one.txt"}) {
		t.Fatalf("paths = %v err = %v", paths, err)
	}
}

func TestReadClipboardFilePathsNone(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{
		"wl-paste --list-types": []byte("text/plain\n"),
	}}
	env := func(string) string { return "" }
	if paths, err := readClipboardFilePathsWith(context.Background(), "linux", env, stub.run); err != nil || paths != nil {
		t.Fatalf("paths = %v err = %v", paths, err)
	}
	if paths, err := readClipboardFilePathsWith(context.Background(), "darwin", env, stub.run); err != nil || paths != nil {
		t.Fatalf("darwin paths = %v err = %v", paths, err)
	}
}

// pi v1.5.2 (b4afdddf) utils/clipboard-image.ts readClipboardImageViaPowerShell:
// the WSL path is translated with wslpath, a nil result or an empty translation
// aborts before PowerShell runs, and a translation containing a quote is
// doubled inside the single-quoted PowerShell string.
func TestReadClipboardImageViaPowerShellTranslatesThePathForWSL(t *testing.T) {
	var scripts []string
	run := func(_ context.Context, command string, args []string, _ int) []byte {
		switch command {
		case "wslpath":
			return []byte("  C:\\Temp\\it's.png \r\n")
		case "powershell.exe":
			script := args[len(args)-1]
			scripts = append(scripts, script)
			return []byte("empty")
		}
		return nil
	}
	if image, failed := readClipboardImageViaPowerShell(context.Background(), run, true); image != nil || failed {
		t.Fatalf("image = %+v failed = %v", image, failed)
	}
	if len(scripts) != 1 {
		t.Fatalf("powershell ran %d times", len(scripts))
	}
	// The translated path is trimmed and its single quote doubled.
	if !strings.Contains(scripts[0], `$path = 'C:\Temp\it''s.png'`) {
		t.Fatalf("script did not carry the translated path:\n%s", scripts[0])
	}
}

// A failed wslpath translation must abort before PowerShell runs, so Windows is
// never asked to save into a Linux path it cannot resolve.
func TestReadClipboardImageViaPowerShellStopsWhenWslpathFails(t *testing.T) {
	for _, translation := range [][]byte{nil, []byte("   \r\n")} {
		var ranPowerShell bool
		run := func(_ context.Context, command string, _ []string, _ int) []byte {
			if command == "powershell.exe" {
				ranPowerShell = true
			}
			return translation
		}
		if image, failed := readClipboardImageViaPowerShell(context.Background(), run, true); image != nil || failed {
			t.Fatalf("image = %+v failed = %v for translation %q", image, failed, translation)
		}
		if ranPowerShell {
			t.Fatalf("powershell ran after a failed wslpath (%q)", translation)
		}
	}
}

// Without wsl there is no wslpath step at all: the temp path is passed through.
func TestReadClipboardImageViaPowerShellWithoutWSLSkipsWslpath(t *testing.T) {
	var calls []string
	run := func(_ context.Context, command string, _ []string, _ int) []byte {
		calls = append(calls, command)
		return []byte("empty")
	}
	readClipboardImageViaPowerShell(context.Background(), run, false)
	if len(calls) != 1 || calls[0] != "powershell.exe" {
		t.Fatalf("calls = %v, want only powershell.exe", calls)
	}
}

// On Windows the platform read is the PowerShell one.
func TestReadClipboardImageOnWindowsUsesPowerShell(t *testing.T) {
	var ranPowerShell bool
	run := func(_ context.Context, command string, _ []string, _ int) []byte {
		if command == "powershell.exe" {
			ranPowerShell = true
		}
		return []byte("empty")
	}
	image, err := readClipboardImageWith(context.Background(), "windows", func(string) string { return "" }, run, noWSL)
	if err != nil || image != nil {
		t.Fatalf("image = %+v err = %v", image, err)
	}
	if !ranPowerShell {
		t.Fatal("the windows path did not use PowerShell")
	}
}

// On darwin the read is pngpaste, which writes the image to stdout; an empty
// read is no image.
func TestReadClipboardImageOnDarwinUsesPngpaste(t *testing.T) {
	stub := &clipboardImageRunnerStub{output: map[string][]byte{"pngpaste -": []byte("PNGDATA")}}
	image, err := readClipboardImageWith(context.Background(), "darwin", func(string) string { return "" }, stub.run, noWSL)
	if err != nil || image == nil || string(image.Bytes) != "PNGDATA" || image.MimeType != "image/png" {
		t.Fatalf("image = %+v err = %v", image, err)
	}
	empty := &clipboardImageRunnerStub{output: map[string][]byte{}}
	if image, err := readClipboardImageWith(context.Background(), "darwin", func(string) string { return "" }, empty.run, noWSL); err != nil || image != nil {
		t.Fatalf("empty read: image = %+v err = %v", image, err)
	}
}

// pi v1.5.2 (b4afdddf) utils/clipboard-image.ts readClipboardImage: on WSL an
// empty Linux clipboard is not proof Windows has no image, so the PowerShell
// read runs and its answer is kept. A non-empty Linux image skips it.
func TestReadClipboardImageOnWSLFallsBackToPowerShellOnlyWhenEmpty(t *testing.T) {
	wslEnv := func(key string) string {
		switch key {
		case "WSL_DISTRO_NAME":
			return "Ubuntu"
		case "WAYLAND_DISPLAY":
			return "wayland-0"
		}
		return ""
	}
	// Nothing on the Linux side: PowerShell answers with an empty clipboard, and
	// the fallback must have been attempted.
	var calls []string
	emptyRun := func(_ context.Context, command string, _ []string, _ int) []byte {
		calls = append(calls, command)
		if command == "wl-paste" {
			return []byte("text/plain\n") // list-types: no image type
		}
		return []byte("empty") // powershell: an empty Windows clipboard
	}
	if image, err := readClipboardImageWith(context.Background(), "linux", wslEnv, emptyRun, noWSLHint); err != nil || image != nil {
		t.Fatalf("image = %+v err = %v", image, err)
	}
	sawPowerShell := false
	for _, call := range calls {
		if call == "powershell.exe" {
			sawPowerShell = true
		}
	}
	if !sawPowerShell {
		t.Fatalf("the WSL fallback never ran PowerShell: %v", calls)
	}

	// A Linux image skips the fallback entirely.
	nonEmpty := &clipboardImageRunnerStub{output: map[string][]byte{
		"wl-paste --list-types":                  []byte("image/png\n"),
		"wl-paste --type image/png --no-newline": []byte("PNGBYTES"),
	}}
	image, err := readClipboardImageWith(context.Background(), "linux", wslEnv, nonEmpty.run, noWSLHint)
	if err != nil || image == nil || string(image.Bytes) != "PNGBYTES" {
		t.Fatalf("image = %+v err = %v", image, err)
	}
	for _, call := range nonEmpty.calls {
		if strings.HasPrefix(call, "powershell.exe") {
			t.Fatalf("the WSL fallback ran despite a Linux image: %v", nonEmpty.calls)
		}
	}
}

// noWSLHint reports a WSL environment from the kernel-release hint that
// IsWSL reads when the environment carries no WSL_DISTRO_NAME.
func noWSLHint(string) ([]byte, error) { return []byte("5.15.0-microsoft-standard-WSL2"), nil }

// parseURIList must read a file:// line the way the rest of the package does,
// through filePathFromURL (Node's fileURLToPath). It reimplemented the
// conversion with url.Parse, which disagrees with it on three inputs:
//
//   - file://host/a names a remote host. Node rejects it off localhost
//     ("File URL host must be \"localhost\" or empty"), and filePathFromURL
//     returns an error, but url.Parse accepted it and the host was silently
//     dropped, so the paste resolved to a different local file.
//   - file:///a%2Fb percent-encodes a separator. Node rejects it ("File URL path
//     must not include encoded / characters"); url.Parse decoded it into a real
//     separator, turning one filename into two path segments.
//   - a raw tab is stripped by WHATWG URL preprocessing before parsing, so
//     file:///a<TAB>b names "ab" and must be kept; url.Parse errored and the
//     whole entry was dropped.
func TestParseURIListUsesThePackageFileURLRules(t *testing.T) {
	cases := []struct {
		name, payload string
		want          []string
	}{
		{"plain file url", "file:///tmp/a.png", []string{"/tmp/a.png"}},
		{"escaped space decodes", "file:///tmp/a%20b.png", []string{"/tmp/a b.png"}},
		{"localhost host", "file://localhost/tmp/a.png", []string{"/tmp/a.png"}},
		{"remote host is not a local path", "file://host/tmp/a.png", nil},
		{"encoded slash is not a separator", "file:///tmp/a%2Fb.png", nil},
		{"encoded hash stays a filename", "file:///tmp/a%23b.png", []string{"/tmp/a#b.png"}},
		{"raw tab is stripped and kept", "file:///tmp/a\tb.png", []string{"/tmp/ab.png"}},
		{"non-file line passes through", "/tmp/plain.png", []string{"/tmp/plain.png"}},
		{"comment skipped", "# comment", nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := parseURIList([]byte(testCase.payload))
			if !reflect.DeepEqual(got, testCase.want) {
				t.Fatalf("parseURIList(%q) = %v, want %v", testCase.payload, got, testCase.want)
			}
		})
	}
	// A rejected entry does not discard its neighbours.
	got := parseURIList([]byte("file:///a.png\r\nfile://host/b.png\r\nfile:///c.png"))
	if !reflect.DeepEqual(got, []string{"/a.png", "/c.png"}) {
		t.Fatalf("mixed payload = %v", got)
	}
}

// Path and URI clipboard lines trim with JavaScript String.prototype.trim like
// the rest of clipboard-image.ts: a leading U+FEFF is removed, a leading U+0085
// is kept.
func TestClipboardPathListTrimLikeJavaScript(t *testing.T) {
	if !containsURIList([]byte("\uFEFFtext/uri-list")) {
		t.Fatal("BOM-prefixed text/uri-list target was not recognized")
	}
	if got, want := parsePathLines([]byte("\uFEFF/tmp/a\r\n\u0085/tmp/b")), []string{"/tmp/a", "\u0085/tmp/b"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parsePathLines = %q, want %q", got, want)
	}
	if got, want := parseURIList([]byte("\uFEFFfile:///tmp/a.png\r\n\u0085file:///tmp/b.png")), []string{"/tmp/a.png", "\u0085file:///tmp/b.png"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parseURIList = %q, want %q", got, want)
	}
}

// Reference: pi v1.10.0 23b38e60d utils/clipboard-image.ts baseMimeType trims
// with JavaScript String.trim and lowercases with String.toLowerCase. Go's
// strings.TrimSpace and strings.ToLower disagree on BOM, NEL and U+0130.
func TestClipboardImageMimeNormalizationMatchesJavaScript(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		value string
		want  string
	}{
		{"BOM is trimmed", "\ufeffimage/png", "png"},
		{"NEL is not trimmed", "\u0085image/png", ""},
		{"dotted capital I does not lowercase to i", "\u0130mage/png", ""},
		{"ASCII case folds", "IMAGE/JPEG; charset=binary", "jpg"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ExtensionForImageMimeType(testCase.value); got != testCase.want {
				t.Fatalf("ExtensionForImageMimeType(%q) = %q, want %q", testCase.value, got, testCase.want)
			}
		})
	}
	if got := selectPreferredImageMimeType([]string{"\ufeffimage/png"}); got != "image/png" {
		t.Fatalf("BOM-prefixed type selected %q, want image/png", got)
	}
	if got := selectPreferredImageMimeType([]string{"\u0085image/png", "image/jpeg"}); got != "image/jpeg" {
		t.Fatalf("NEL-prefixed type selected %q, want image/jpeg", got)
	}
}

// Reference: pi v1.10.0 23b38e60d utils/clipboard-image.ts
// readClipboardImageViaPowerShell trims both wslpath output and the PowerShell
// result with JavaScript String.trim (U+FEFF stripped, U+0085 kept).
func TestReadClipboardImageViaPowerShellTrimsLikeJavaScript(t *testing.T) {
	for _, testCase := range []struct {
		name string
		raw  string
		path string
	}{
		{"BOM is whitespace", "\ufeffC:\\Temp\\x.png\r\n", "C:\\Temp\\x.png"},
		{"NEL is not whitespace", "\u0085C:\\Temp\\x.png\r\n", "\u0085C:\\Temp\\x.png"},
	} {
		t.Run("wslpath/"+testCase.name, func(t *testing.T) {
			var script string
			run := func(_ context.Context, command string, args []string, _ int) []byte {
				switch command {
				case "wslpath":
					return []byte(testCase.raw)
				case "powershell.exe":
					script = args[len(args)-1]
					return []byte("empty")
				}
				return nil
			}
			if image, failed := readClipboardImageViaPowerShell(context.Background(), run, true); image != nil || failed {
				t.Fatalf("image = %+v failed = %v", image, failed)
			}
			if !strings.Contains(script, "$path = '"+testCase.path+"'") {
				t.Fatalf("script did not carry the JavaScript-trimmed path %q:\n%s", testCase.path, script)
			}
		})
	}
	for _, testCase := range []struct {
		name      string
		output    string
		wantImage bool
	}{
		{"BOM result is ok", "\ufeffok\ufeff", true},
		{"NEL result is not ok", "\u0085ok\n", false},
	} {
		t.Run("result/"+testCase.name, func(t *testing.T) {
			run := func(_ context.Context, command string, args []string, _ int) []byte {
				if command != "powershell.exe" {
					return nil
				}
				script := args[len(args)-1]
				const prefix = "$path = '"
				_, after, ok := strings.Cut(script, prefix)
				if !ok {
					t.Fatalf("script has no path assignment: %s", script)
				}
				rest := after
				end := strings.IndexByte(rest, '\'')
				if end < 0 {
					t.Fatalf("script path is unterminated: %s", script)
				}
				if err := os.WriteFile(rest[:end], []byte("PNGDATA"), 0o600); err != nil {
					t.Fatal(err)
				}
				return []byte(testCase.output)
			}
			image, failed := readClipboardImageViaPowerShell(context.Background(), run, false)
			if failed {
				t.Fatal("failed must be false")
			}
			if (image != nil) != testCase.wantImage {
				t.Fatalf("image = %+v, want present=%v", image, testCase.wantImage)
			}
		})
	}
}
