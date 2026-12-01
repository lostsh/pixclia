// Command rawroom is a fast photo editor for scripts and AI agents.
//
//	rawroom edit in.jpg -o out.jpg --set exposure=0.3 --resize 2048
//	rawroom batch --recipe look.json --out-dir out/ 'photos/*.jpg'
//	rawroom info | analyze | auto | preview | contact | compare | schema | formats | mcp | version
//
// The original forms keep working: `rawroom in.jpg out.jpg --set ...`,
// `rawroom --batch jobs.json`, `rawroom --list-params`, `xmp2json` and
// `hald2cube`. Every command accepts --json: results go to stdout as one
// JSON document with stable keys, and errors go to stderr as
// {"error":{"code","message","hint"}} with a documented exit status (see
// exit codes below and docs/cli.md).
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"io/fs"
	"os"
	"runtime"
	"strings"

	"github.com/lostsh/rawroom/internal/develop"
	"github.com/lostsh/rawroom/internal/raw"
)

// Exit codes. Agents branch on these, so they never change meaning.
const (
	exitOK          = 0
	exitFailure     = 1 // processing failed (decode, render, write)
	exitUsage       = 2 // bad command line
	exitInvalid     = 3 // invalid recipe, params or job file
	exitNotFound    = 4 // input file or directory missing
	exitUnsupported = 5 // format or feature not supported (yet)
	exitPartial     = 6 // batch finished, some jobs failed
)

// version is set at release time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

const usage = `rawroom — photo editor for scripts and AI agents

usage:
  rawroom edit IN... (-o OUT | --out-dir DIR) [edit options]
  rawroom batch JOBS.json | --recipe R.json --out-dir DIR INPUTS...
  rawroom info FILE...            metadata without decoding pixels
  rawroom analyze FILE...         exposure, clipping, cast, colour, noise, skin (JSON)
  rawroom auto FILE... [--look natural] [-o recipe.json]   solve exposure/WB/tones to targets
  rawroom preview IN OUT [--max 1024] [edit options]       fast small render
  rawroom contact FILES... -o sheet.jpg [--cell 256] [--cols N]   labelled contact sheet
  rawroom compare A B             difference metrics
  rawroom schema | params | formats | version
  rawroom mcp                     Model Context Protocol server on stdio
  rawroom preset import P.xmp     preset (.xmp .lrtemplate .pp3 .costyle .dtstyle) -> params; alias xmp2json
  rawroom lut convert IN OUT.cube [--size 33]   any supported LUT format -> .cube
  rawroom hald2cube in.png out.cube [--size N]

edit options:
  --recipe R.json  --params P.json  --preset P.xmp  --set k=v,...  --lut F.cube|F.png
  --crop l,t,r,b | px:x,y,w,h [@W:H]  --aspect W:H  --rotate 90  --flip h|v  --angle DEG
  --resize 2048|WxH|Wx|xH|50%[^!]  --filter lanczos|bilinear|box
  --quality Q  --depth 8|16  --format jpeg|png  --max-dim N  --max-bytes N
  --raw-demosaic X --raw-wb X --raw-tint N --raw-highlights X --raw-base X
  --name TEMPLATE ({name} {ext} {look} {index} {dir})  --look NAME  --jobs N
  --dry-run  --save-recipe R.json  --times T.json  --json

legacy:
  rawroom IN OUT [edit options]      rawroom --batch JOBS.json [--times T] [--jobs N]
  rawroom --list-params

exit codes: 0 ok, 1 failure, 2 usage, 3 invalid recipe/params, 4 not found,
5 unsupported, 6 batch partly failed. Docs: AGENTS.md, docs/cli.md.`

// cliError is an error with a machine code, a hint for the caller and an
// exit status.
type cliError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	exit    int
	cause   error
}

func (e *cliError) Error() string { return e.Message }
func (e *cliError) Unwrap() error { return e.cause }

func usageErr(format string, a ...any) *cliError {
	return &cliError{Code: "usage", Message: fmt.Sprintf(format, a...), Hint: "run rawroom --help", exit: exitUsage}
}

func invalidErr(err error) *cliError {
	var ce *cliError
	if errors.As(err, &ce) {
		return ce
	}
	return &cliError{Code: "invalid_recipe", Message: err.Error(),
		Hint: "rawroom params lists every parameter with its range; rawroom schema prints the recipe JSON Schema",
		exit: exitInvalid, cause: err}
}

// classify maps any error to a cliError with a code and exit status.
func classify(err error) *cliError {
	var ce *cliError
	if errors.As(err, &ce) {
		return ce
	}
	msg := err.Error()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &cliError{Code: "not_found", Message: msg, Hint: "check the path (globs must match at least one file)", exit: exitNotFound, cause: err}
	case errors.Is(err, develop.ErrNotImplemented):
		return &cliError{Code: "not_implemented", Message: msg,
			Hint: "this raw development feature is not implemented; try the default --raw-* options, or `rawroom preview` (embedded preview)", exit: exitUnsupported, cause: err}
	case errors.Is(err, raw.ErrUnsupported), errors.Is(err, image.ErrFormat),
		strings.Contains(msg, "invalid JPEG format"), strings.Contains(msg, "not a PNG file"):
		return &cliError{Code: "unsupported_format", Message: msg, Hint: "rawroom formats lists the supported inputs", exit: exitUnsupported, cause: err}
	case strings.Contains(msg, "unknown parameter"), strings.Contains(msg, "out of range"),
		strings.Contains(msg, "parameter "), strings.Contains(msg, "recipe"), strings.Contains(msg, "output."):
		return invalidErr(err)
	}
	return &cliError{Code: "failed", Message: msg, exit: exitFailure, cause: err}
}

func main() {
	stop := startProfiling()
	code := runMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// runMain runs a command and reports its error on stderr (as JSON when
// --json is among the arguments). It returns the exit status.
func runMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	err := runIO(args, stdin, stdout, stderr)
	if err == nil {
		return exitOK
	}
	ce := classify(err)
	if wantsJSON(args) {
		b, _ := json.Marshal(map[string]any{"error": ce})
		fmt.Fprintf(stderr, "%s\n", b)
	} else {
		fmt.Fprintln(stderr, "rawroom:", ce.Message)
		if ce.Hint != "" && ce.exit != exitFailure {
			fmt.Fprintln(stderr, "hint:", ce.Hint)
		}
	}
	return ce.exit
}

func wantsJSON(args []string) bool {
	for _, a := range args {
		if a == "--json" || a == "--json=true" {
			return true
		}
		if a == "--" {
			break
		}
	}
	return false
}

// run is the entry point used by the tests: stdout and stderr of the
// process.
func run(args []string) error { return runIO(args, os.Stdin, os.Stdout, os.Stderr) }

// env carries the output streams and the output mode of one command.
type env struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	json           bool
}

// emit writes v as JSON (in --json mode) or calls text to print it.
func (e *env) emit(v any, text func(w io.Writer)) error {
	if e.json || text == nil {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(e.stdout, "%s\n", b)
		return err
	}
	text(e.stdout)
	return nil
}

// warn prints a warning on stderr unless in JSON mode (where warnings are
// part of the result instead).
func (e *env) warn(format string, a ...any) {
	if !e.json {
		fmt.Fprintf(e.stderr, "warning: "+format+"\n", a...)
	}
}

var commands = map[string]func(e *env, args []string) error{
	"edit":      cmdEdit,
	"batch":     cmdBatch,
	"info":      cmdInfo,
	"analyze":   cmdAnalyze,
	"analyse":   cmdAnalyze,
	"auto":      cmdAuto,
	"preview":   cmdPreview,
	"contact":   cmdContact,
	"compare":   cmdCompare,
	"schema":    cmdSchema,
	"params":    cmdParams,
	"formats":   cmdFormats,
	"version":   cmdVersion,
	"mcp":       cmdMCP,
	"xmp2json":  cmdXMP2JSON,
	"hald2cube": cmdHald2Cube,
	"preset":    cmdPreset,
	"lut":       cmdLUT,
	"help":      func(e *env, _ []string) error { fmt.Fprintln(e.stdout, usage); return nil },
}

func runIO(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	e := &env{stdin: stdin, stdout: stdout, stderr: stderr, json: wantsJSON(args)}
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return usageErr("no command")
	}
	if cmd, ok := commands[args[0]]; ok {
		return cmd(e, args[1:])
	}
	// Legacy forms.
	for i, a := range args {
		switch a {
		case "-h", "--help":
			fmt.Fprintln(stdout, usage)
			return nil
		case "--version":
			return cmdVersion(e, nil)
		case "--list-params":
			return cmdParams(e, []string{"--names"})
		case "--batch":
			if i+1 >= len(args) {
				return usageErr("--batch needs a value")
			}
			rest := append(append([]string{}, args[:i]...), args[i+2:]...)
			return cmdBatch(e, append([]string{args[i+1]}, rest...))
		}
	}
	if strings.HasPrefix(args[0], "-") || len(args) < 2 {
		return usageErr("unknown command %q", args[0])
	}
	return cmdEdit(e, args)
}

// defaultJobs is the number of images processed at once: enough to keep
// every core busy while one image is decoding or encoding (single-threaded
// stages), not so many that memory or cache thrash. Rendering itself is
// already parallel over rows, so a handful of images in flight saturates
// the machine.
func defaultJobs(n int) int {
	j := min(max(runtime.NumCPU()/2, 2), 6)
	return max(1, min(j, n))
}
