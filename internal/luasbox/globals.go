package luasbox

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/goodsign/monday"
	"github.com/jeandeaual/go-locale"
)

type luaRuntimeGlobals struct {
	Date             string // Current Date
	Time             string // Current time
	Language         string // Preferred Language of user as defined by system locale
	Region           string // Country of user as defined by system locale
	PlatformTriple   string // arch-vendor-os/abi
	WorkingDirectory string // defaults to pwd, unless changed by user
}

var luaGlobals luaRuntimeGlobals

// systemLocale is resolved once at startup: go-locale shells out to the
// platform's locale tools (e.g. `defaults` on macOS), and the result only
// feeds cosmetic date/time formats — so it must neither be re-paid as a
// subprocess on every sandbox creation nor abort the process on failure.
var systemLocale monday.Locale

func must[T any](r T, err error) T {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	return r
}

// localeStr is must()'s non-fatal sibling for the cosmetic locale lookups:
// on failure it reports and returns "" so callers fall back to the
// built-in default formats. The old must()/os.Exit path turned a flaky
// `defaults` crash into a fatal error for every running test and request.
func localeStr(get func() (string, error)) string {
	v, err := get()
	if err != nil {
		fmt.Fprintln(os.Stderr, "simplgent: locale lookup failed, using defaults:", err)
		return ""
	}
	return v
}

func init() {
	// Format locale first: getDateTimeStrs reads systemLocale. go-locale
	// returns hyphens (en-US) but monday uses underscores (en_US).
	systemLocale = monday.Locale(strings.ReplaceAll(localeStr(locale.GetLocale), "-", "_"))

	dateStr, timeStr := getDateTimeStrs()

	luaGlobals.Date = dateStr
	luaGlobals.Time = timeStr

	luaGlobals.Language = localeStr(locale.GetLanguage)
	luaGlobals.Region = localeStr(locale.GetRegion)
	luaGlobals.PlatformTriple = fmt.Sprintf("%s-unknown-%s", runtime.GOARCH, runtime.GOOS)
	luaGlobals.WorkingDirectory = must(os.Getwd())
}

func getDateTimeStrs() (dateStr string, timeStr string) {
	now := time.Now()

	longFmt, hasLong := monday.FullFormatsByLocale[systemLocale]
	dateFmt, hasDate := monday.DateTimeFormatsByLocale[systemLocale]

	if hasLong {
		dateStr = monday.Format(now, longFmt, systemLocale)
	} else {
		dateStr = now.Format("Monday, January 2, 2006")
	}
	if hasDate {
		timeStr = monday.Format(now, dateFmt, systemLocale)
	} else {
		timeStr = now.Format("1/2/2006 3:04:05 PM")
	}
	return
}

func SetWorkingDirectory(newwd string) {
	luaGlobals.WorkingDirectory = newwd
}

// GetLuaRuntimeGlobals returns the runtime globals with refreshed date and
// time. It copies the shared struct instead of mutating it so concurrent
// sandbox creation (e.g. parallel plan tool calls) is race-free.
func GetLuaRuntimeGlobals() luaRuntimeGlobals {
	dateStr, timeStr := getDateTimeStrs()
	return luaRuntimeGlobals{
		Date:             dateStr,
		Time:             timeStr,
		Language:         luaGlobals.Language,
		Region:           luaGlobals.Region,
		PlatformTriple:   luaGlobals.PlatformTriple,
		WorkingDirectory: luaGlobals.WorkingDirectory,
	}
}
