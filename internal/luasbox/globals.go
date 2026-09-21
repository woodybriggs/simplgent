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

func must[T any](r T, err error) T {
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", err)
		os.Exit(1)
	}

	return r
}

func init() {
	dateStr, timeStr := getDateTimeStrs()

	luaGlobals.Date = dateStr
	luaGlobals.Time = timeStr

	luaGlobals.Language = must(locale.GetLanguage())
	luaGlobals.Region = must(locale.GetRegion())
	luaGlobals.PlatformTriple = fmt.Sprintf("%s-unknown-%s", runtime.GOARCH, runtime.GOOS)
	luaGlobals.WorkingDirectory = must(os.Getwd())
}

func getDateTimeStrs() (dateStr string, timeStr string) {
	now := time.Now()
	// go-locale returns hyphens (en-US) but monday uses underscores (en_US).
	systemLocale := monday.Locale(strings.ReplaceAll(string(must(locale.GetLocale())), "-", "_"))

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

func GetLuaRuntimeGlobals() luaRuntimeGlobals {
	dateStr, timeStr := getDateTimeStrs()
	luaGlobals.Date = dateStr
	luaGlobals.Time = timeStr
	return luaGlobals
}
