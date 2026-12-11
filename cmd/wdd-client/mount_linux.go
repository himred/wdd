package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// mounted tells whether dir is mounted apart from its parent top: another
// device, or a mount point of its own (a bind mount of the same disk).
func mounted(dir, top string) bool {
	var a, b syscall.Stat_t
	if syscall.Stat(dir, &a) == nil && syscall.Stat(top, &b) == nil && a.Dev != b.Dev {
		return true
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	defer f.Close()
	want := filepath.Clean(dir)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		// id parent major:minor root mountpoint ...
		fields := strings.Fields(sc.Text())
		if len(fields) > 4 && unescapeMount(fields[4]) == want {
			return true
		}
	}
	return false
}

// unescapeMount decodes the octal escapes of mountinfo (\040 is a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			v := 0
			ok := true
			for _, c := range s[i+1 : i+4] {
				if c < '0' || c > '7' {
					ok = false
					break
				}
				v = v*8 + int(c-'0')
			}
			if ok {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
