package lua

import (
	"bufio"
	"fmt"
	"io"
	"io/ioutil"
	"os"
	"strings"
)

const fileHandle = "FILE*"
const input = "_IO_input"
const output = "_IO_output"

type stream struct {
	f     *os.File
	close Function
	br    *bufio.Reader
}

func toStream(l *State) *stream { return CheckUserData(l, 1, fileHandle).(*stream) }

func toFile(l *State) *os.File {
	s := toStream(l)
	if s.close == nil {
		Errorf(l, "attempt to use a closed file")
	}
	l.assert(s.f != nil)
	return s.f
}

func toReader(l *State) *bufio.Reader {
	return toStream(l).br
}

func newStream(l *State, f *os.File, close Function) *stream {
	s := &stream{f: f, close: close}
	if f != nil {
		s.br = bufio.NewReader(f)
	}
	l.PushUserData(s)
	SetMetaTableNamed(l, fileHandle)
	return s
}

func newFile(l *State) *stream {
	return newStream(l, nil, func(l *State) int { return FileResult(l, toStream(l).f.Close(), "") })
}

func ioFile(l *State, name string) *os.File {
	l.Field(RegistryIndex, name)
	s := l.ToUserData(-1).(*stream)
	if s.close == nil {
		Errorf(l, fmt.Sprintf("standard %s file is closed", name[len("_IO_"):]))
	}
	return s.f
}

func forceOpen(l *State, name, mode string) {
	s := newFile(l)
	flags, err := flags(mode)
	if err == nil {
		s.f, err = os.OpenFile(name, flags, 0666)
	}
	if err != nil {
		Errorf(l, fmt.Sprintf("cannot open file '%s' (%s)", name, err.Error()))
	}
	// Initialize the buffered reader after opening.
	s.br = bufio.NewReader(s.f)
}

func ioFileHelper(name, mode string) Function {
	return func(l *State) int {
		if !l.IsNoneOrNil(1) {
			if name, ok := l.ToString(1); ok {
				forceOpen(l, name, mode)
			} else {
				toFile(l)
				l.PushValue(1)
			}
			l.SetField(RegistryIndex, name)
		}
		l.Field(RegistryIndex, name)
		return 1
	}
}

func closeHelper(l *State) int {
	s := toStream(l)
	close := s.close
	s.close = nil
	return close(l)
}

func close(l *State) int {
	if l.IsNone(1) {
		l.Field(RegistryIndex, output)
	}
	toFile(l)
	return closeHelper(l)
}

func write(l *State, f *os.File, argIndex int) int {
	var err error
	for argCount := l.Top(); argIndex < argCount && err == nil; argIndex++ {
		if n, ok := l.ToNumber(argIndex); ok {
			_, err = f.WriteString(numberToString(n))
		} else {
			_, err = f.WriteString(CheckString(l, argIndex))
		}
	}
	if err == nil {
		return 1
	}
	return FileResult(l, err, "")
}

func readNumber(l *State, br *bufio.Reader) error {
	n, err := fmt.Fscanf(br, "%f")
	_ = n
	if err == nil {
		l.PushNumber(0) // placeholder, overwritten below
		// Re-read to actually get the value.
		br.UnreadByte() // can't easily do this with Fscanf
	}
	// Use a simpler approach: read tokens until non-number.
	var buf strings.Builder
	for {
		b, err := br.ReadByte()
		if err != nil {
			break
		}
		// Stop at whitespace.
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			break
		}
		buf.WriteByte(b)
	}
	s := buf.String()
	if s == "" {
		l.PushNil()
		return io.EOF
	}
	var num float64
	if _, err := fmt.Sscanf(s, "%f", &num); err == nil {
		l.PushNumber(num)
	} else {
		l.PushNil()
	}
	return nil
}

// readLineOnce reads one line from br. If keepNewline is true the trailing
// newline is included in the result. Returns the line and whether EOF was hit
// with no data read.
func readLineOnce(br *bufio.Reader, keepNewline bool) (string, error) {
	var buf strings.Builder
	for {
		b, err := br.ReadByte()
		if err != nil {
			return buf.String(), err
		}
		if b == '\n' {
			if keepNewline {
				buf.WriteByte(b)
			}
			return buf.String(), nil
		}
		if b == '\r' {
			// Consume optional \n after \r.
			next, err := br.ReadByte()
			if err == nil && next != '\n' {
				br.UnreadByte()
			}
			if keepNewline {
				buf.WriteString("\n")
			}
			return buf.String(), nil
		}
		buf.WriteByte(b)
	}
}

func readAll(br *bufio.Reader) (string, error) {
	data, err := ioutil.ReadAll(br)
	return string(data), err
}

func read(l *State, br *bufio.Reader, argIndex int) int {
	nargs := l.Top() - argIndex + 1
	if nargs <= 0 {
		// No format args — default to *l.
		line, err := readLineOnce(br, false)
		if err == io.EOF {
			l.PushNil()
			return 1
		}
		if err != nil {
			return FileResult(l, err, "")
		}
		l.PushString(line)
		return 1
	}

	resultCount := 0
	for i := 0; i < nargs; i++ {
		idx := argIndex + i
		// Numeric arg → byte count.
		if n, ok := l.ToInteger(idx); ok && l.IsNumber(idx) {
			buf := make([]byte, n)
			nRead, err := io.ReadFull(br, buf)
			if err != nil && err != io.ErrUnexpectedEOF {
				if err == io.EOF || nRead == 0 {
					l.PushNil()
					resultCount++
					continue
				}
				l.PushNil()
				resultCount++
				continue
			}
			l.PushString(string(buf[:nRead]))
			resultCount++
			continue
		}

		format := OptString(l, idx, "*l")
		switch format {
		case "*l":
			line, err := readLineOnce(br, false)
			if err == io.EOF {
				l.PushNil()
			} else if err != nil {
				l.PushNil()
			} else {
				l.PushString(line)
			}
			resultCount++

		case "*L":
			line, err := readLineOnce(br, true)
			if err == io.EOF {
				l.PushNil()
			} else if err != nil {
				l.PushNil()
			} else {
				l.PushString(line)
			}
			resultCount++

		case "*a":
			data, err := readAll(br)
			if err != nil && err != io.EOF {
				l.PushNil()
			} else {
				l.PushString(data)
			}
			resultCount++

		case "*n":
			err := readNumber(l, br)
			if err == io.EOF {
				// readNumber already pushed nil
			}
			resultCount++

		default:
			// Unknown format — push nil.
			l.PushNil()
			resultCount++
		}
	}
	return resultCount
}

func readLine(l *State) int {
	s := l.ToUserData(UpValueIndex(1)).(*stream)
	argCount, _ := l.ToInteger(UpValueIndex(2))
	if s.close == nil {
		Errorf(l, "file is already closed")
	}
	l.SetTop(1)
	for i := 1; i <= argCount; i++ {
		l.PushValue(UpValueIndex(3 + i))
	}
	resultCount := read(l, s.br, 2)
	l.assert(resultCount > 0)
	if !l.IsNil(-resultCount) {
		return resultCount
	}
	if resultCount > 1 {
		m, _ := l.ToString(-resultCount + 1)
		Errorf(l, m)
	}
	if l.ToBoolean(UpValueIndex(3)) {
		l.SetTop(0)
		l.PushValue(UpValueIndex(1))
		closeHelper(l)
	}
	return 0
}

func lines(l *State, shouldClose bool) {
	argCount := l.Top() - 1
	ArgumentCheck(l, argCount <= MinStack-3, MinStack-3, "too many options")
	l.PushValue(1)
	l.PushInteger(argCount)
	l.PushBoolean(shouldClose)
	for i := 1; i <= argCount; i++ {
		l.PushValue(i + 1)
	}
	l.PushGoClosure(readLine, uint8(3+argCount))
}

func flags(m string) (f int, err error) {
	if len(m) > 0 && m[len(m)-1] == 'b' {
		m = m[:len(m)-1]
	}
	switch m {
	case "r":
		f = os.O_RDONLY
	case "r+":
		f = os.O_RDWR
	case "w":
		f = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	case "w+":
		f = os.O_RDWR | os.O_CREATE | os.O_TRUNC
	case "a":
		f = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	case "a+":
		f = os.O_RDWR | os.O_CREATE | os.O_APPEND
	default:
		err = os.ErrInvalid
	}
	return
}

var ioLibrary = []RegistryFunction{
	{"close", close},
	{"flush", func(l *State) int { return FileResult(l, ioFile(l, output).Sync(), "") }},
	{"input", ioFileHelper(input, "r")},
	{"lines", func(l *State) int {
		if l.IsNone(1) {
			l.PushNil()
		}
		if l.IsNil(1) { // No file name.
			l.Field(RegistryIndex, input)
			l.Replace(1)
			toFile(l)
			lines(l, false)
		} else {
			forceOpen(l, CheckString(l, 1), "r")
			l.Replace(1)
			lines(l, true)
		}
		return 1
	}},
	{"open", func(l *State) int {
		name := CheckString(l, 1)
		flags, err := flags(OptString(l, 2, "r"))
		s := newFile(l)
		ArgumentCheck(l, err == nil, 2, "invalid mode")
		s.f, err = os.OpenFile(name, flags, 0666)
		if err == nil {
			s.br = bufio.NewReader(s.f)
			return 1
		}
		return FileResult(l, err, name)
	}},
	{"output", ioFileHelper(output, "w")},
	{"popen", func(l *State) int { Errorf(l, "'popen' not supported"); panic("unreachable") }},
	{"read", func(l *State) int {
		l.Field(RegistryIndex, input)
		s := l.ToUserData(-1).(*stream)
		l.Pop(1) // pop stdin, keep io at 1 and format args
		return read(l, s.br, 2)
	}},
	{"tmpfile", func(l *State) int {
		s := newFile(l)
		f, err := ioutil.TempFile("", "")
		if err == nil {
			s.f = f
			s.br = bufio.NewReader(f)
			return 1
		}
		return FileResult(l, err, "")
	}},
	{"type", func(l *State) int {
		CheckAny(l, 1)
		if f, ok := TestUserData(l, 1, fileHandle).(*stream); !ok {
			l.PushNil()
		} else if f.close == nil {
			l.PushString("closed file")
		} else {
			l.PushString("file")
		}
		return 1
	}},
	{"write", func(l *State) int { return write(l, ioFile(l, output), 1) }},
}

var fileHandleMethods = []RegistryFunction{
	{"close", close},
	{"flush", func(l *State) int { return FileResult(l, toFile(l).Sync(), "") }},
	{"lines", func(l *State) int { toFile(l); lines(l, false); return 1 }},
	{"read", func(l *State) int { return read(l, toReader(l), 2) }},
	{"seek", func(l *State) int {
		whence := []int{os.SEEK_SET, os.SEEK_CUR, os.SEEK_END}
		f := toFile(l)
		op := CheckOption(l, 2, "cur", []string{"set", "cur", "end"})
		p3 := OptNumber(l, 3, 0)
		offset := int64(p3)
		ArgumentCheck(l, float64(offset) == p3, 3, "not an integer in proper range")
		ret, err := f.Seek(offset, whence[op])
		if err != nil {
			return FileResult(l, err, "")
		}
		// Reset the buffered reader after seeking.
		toStream(l).br.Reset(f)
		l.PushNumber(float64(ret))
		return 1
	}},
	{"setvbuf", func(l *State) int { // Files are unbuffered in Go. Fake support for now.
		return FileResult(l, nil, "")
	}},
	{"write", func(l *State) int { l.PushValue(1); return write(l, toFile(l), 2) }},
	//	{"__gc", },
	{"__tostring", func(l *State) int {
		if s := toStream(l); s.close == nil {
			l.PushString("file (closed)")
		} else {
			l.PushString(fmt.Sprintf("file (%p)", s.f))
		}
		return 1
	}},
}

func dontClose(l *State) int {
	toStream(l).close = dontClose
	l.PushNil()
	l.PushString("cannot close standard file")
	return 2
}

func registerStdFile(l *State, f *os.File, reg, name string) {
	newStream(l, f, dontClose)
	if reg != "" {
		l.PushValue(-1)
		l.SetField(RegistryIndex, reg)
	}
	l.SetField(-2, name)
}

// IOOpen opens the io library. Usually passed to Require.
func IOOpen(l *State) int {
	NewLibrary(l, ioLibrary)

	NewMetaTable(l, fileHandle)
	l.PushValue(-1)
	l.SetField(-2, "__index")
	SetFunctions(l, fileHandleMethods, 0)
	l.Pop(1)

	registerStdFile(l, os.Stdin, input, "stdin")
	registerStdFile(l, os.Stdout, output, "stdout")
	registerStdFile(l, os.Stderr, "", "stderr")

	return 1
}
