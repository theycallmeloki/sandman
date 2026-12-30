package cli

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

// flagHelpRequested reports whether args asks for help before a "--"
// terminator (legacy verbs pass raw args to their own flag sets).
func flagHelpRequested(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		switch a {
		case "-h", "-help", "--help":
			return true
		}
	}
	return false
}

// HandleLegacyHelp intercepts -h/--help for legacy DisableFlagParsing verbs
// and renders cobra-style help on stdout (exit 0), preserving the verb's own
// flag list instead of writing stdlib flag usage to stderr.
func HandleLegacyHelp(fs *flag.FlagSet, args []string) bool {
	if !flagHelpRequested(args) {
		return false
	}
	m, ok := CommandMetadataFor(fs.Name())
	if !ok {
		m = CommandMetadata{Path: fs.Name(), Short: fs.Name()}
	}
	fmt.Println(m.Short)
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Printf("  sandman %s [flags]\n", m.Synopsis())
	fmt.Println()
	fmt.Println("Flags:")
	fs.SetOutput(os.Stdout)
	fs.PrintDefaults()
	fmt.Printf("  -h, --help   help for %s\n", fs.Name())
	if strings.TrimSpace(m.Example) != "" {
		fmt.Println()
		fmt.Println("Examples:")
		fmt.Println(strings.TrimRight(m.Example, "\n"))
	}
	return true
}
