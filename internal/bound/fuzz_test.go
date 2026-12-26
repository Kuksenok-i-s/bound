package bound

import "testing"

func FuzzSimpleArgv(f *testing.F) {
	for _, seed := range []string{
		`go test ./...`,
		`echo "a b" 'c d'`,
		`go test ./... | tail -5`,
		`FOO=1 BAR=2 go test -v ./pkg`,
		`python3 -c "print('hi')"`,
		`find . -name '*.go'`,
		``,
		`\`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, cmd string) {
		argv, ok := simpleArgv(cmd, false)
		if !ok {
			return
		}
		if len(argv) == 0 {
			t.Fatalf("ok with empty argv for %q", cmd)
		}
		// Round-trip through ShellQuote must remain simple when original was.
		again, ok2 := simpleArgv(ShellQuote(argv), false)
		if !ok2 {
			return // quoting may introduce forms we reject; that is fine
		}
		if len(again) != len(argv) {
			t.Fatalf("quote round-trip length: %q -> %q", argv, again)
		}
	})
}
