package shell

import (
	"errors"
	"strings"
)

// Args holds parsed command line options.
type Args struct {
	ConfigPath   string
	HasConfigArg bool
	Hidden       bool
}

// ParseArgs parses --config <path>, --config=<path> and --hidden.
func ParseArgs(argv []string) (Args, error) {
	var args Args
	for index := 0; index < len(argv); index++ {
		arg := argv[index]
		switch {
		case arg == "--hidden":
			args.Hidden = true
		case arg == "--config":
			if index+1 >= len(argv) || strings.TrimSpace(argv[index+1]) == "" {
				return Args{}, errors.New("--config requires a path argument")
			}
			index++
			args.ConfigPath = argv[index]
			args.HasConfigArg = true
		case strings.HasPrefix(arg, "--config="):
			value := strings.TrimPrefix(arg, "--config=")
			if strings.TrimSpace(value) == "" {
				return Args{}, errors.New("--config requires a path argument")
			}
			args.ConfigPath = value
			args.HasConfigArg = true
		}
	}
	return args, nil
}
