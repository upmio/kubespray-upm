package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/upmio/kubespray-upm/upmctl/internal/app"
)

type configInitArguments struct {
	file           string
	source         string
	interactive    bool
	nonInteractive bool
}

func (c *CLI) runConfig(ctx context.Context, opts options, args []string) int {
	if len(args) == 0 {
		return c.writeError(opts, &app.Error{Code: "UPMCTL_USAGE", Message: "config subcommand is required", Remediation: "use config init or config validate", ExitCode: 2})
	}
	switch args[0] {
	case "init":
		parsed, err := parseConfigInitArguments(args[1:])
		if err != nil {
			return c.writeError(opts, configInitUsageError(err))
		}
		if opts.workspace != "" {
			return c.writeError(opts, &app.Error{Code: "UPMCTL_USAGE", Message: "config init --file cannot be combined with --workspace", Remediation: "run config init with only explicit --file and --from paths", ExitCode: 2})
		}
		if !parsed.nonInteractive {
			return c.interactiveConfigInitUnavailable(opts)
		}
		result, appErr := c.service.InitEnvironmentConfig(ctx, app.ConfigInitRequest{File: parsed.file, Source: parsed.source})
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
		return c.writeSuccess(opts, "ConfigInitResult", result, textConfigInitResult)
	case "validate":
		file, err := parseConfigValidateArguments(args[1:])
		if err != nil {
			return c.writeError(opts, configValidateUsageError(err))
		}
		if file == "" {
			validation, appErr := c.service.ValidateConfig(c.cwd, opts.workspace)
			if appErr != nil {
				return c.writeError(opts, appErr)
			}
			code := c.writeSuccess(opts, "ConfigValidation", validation, textConfigValidation)
			if code != 0 {
				return code
			}
			if !validation.Validation.Valid || !validation.Validation.Complete {
				return 3
			}
			return 0
		}
		if opts.workspace != "" {
			return c.writeError(opts, &app.Error{Code: "UPMCTL_USAGE", Message: "config validate --file cannot be combined with --workspace", Remediation: "run config validate --file FILE without a workspace", ExitCode: 2})
		}
		validation, appErr := c.service.ValidateEnvironmentConfig(ctx, file)
		if appErr != nil {
			return c.writeError(opts, appErr)
		}
		if code := c.writeSuccess(opts, "EnvironmentConfigValidation", validation, textEnvironmentConfigValidation); code != 0 {
			return code
		}
		if !validation.Valid {
			return 3
		}
		return 0
	default:
		return c.writeError(opts, &app.Error{Code: "UPMCTL_NOT_IMPLEMENTED", Message: fmt.Sprintf("config command %q is not implemented", strings.Join(args, " ")), Remediation: "available config commands are init and validate", ExitCode: 3})
	}
}

func parseConfigInitArguments(args []string) (configInitArguments, error) {
	var result configInitArguments
	for index := 0; index < len(args); index++ {
		argument := args[index]
		switch {
		case argument == "--file":
			if result.file != "" {
				return result, fmt.Errorf("--file may be specified only once")
			}
			index++
			if index >= len(args) || args[index] == "" {
				return result, fmt.Errorf("--file requires a value")
			}
			result.file = args[index]
		case strings.HasPrefix(argument, "--file="):
			if result.file != "" {
				return result, fmt.Errorf("--file may be specified only once")
			}
			result.file = strings.TrimPrefix(argument, "--file=")
			if result.file == "" {
				return result, fmt.Errorf("--file requires a value")
			}
		case argument == "--from":
			if result.source != "" {
				return result, fmt.Errorf("--from may be specified only once")
			}
			index++
			if index >= len(args) || args[index] == "" {
				return result, fmt.Errorf("--from requires a value")
			}
			result.source = args[index]
		case strings.HasPrefix(argument, "--from="):
			if result.source != "" {
				return result, fmt.Errorf("--from may be specified only once")
			}
			result.source = strings.TrimPrefix(argument, "--from=")
			if result.source == "" {
				return result, fmt.Errorf("--from requires a value")
			}
		case argument == "--interactive":
			if result.interactive {
				return result, fmt.Errorf("--interactive may be specified only once")
			}
			result.interactive = true
		case argument == "--non-interactive":
			if result.nonInteractive {
				return result, fmt.Errorf("--non-interactive may be specified only once")
			}
			result.nonInteractive = true
		default:
			return result, fmt.Errorf("unexpected config init argument %q", argument)
		}
	}
	if result.file == "" {
		return result, fmt.Errorf("--file is required")
	}
	if result.interactive && result.nonInteractive {
		return result, fmt.Errorf("--interactive and --non-interactive are mutually exclusive")
	}
	if result.nonInteractive && result.source == "" {
		return result, fmt.Errorf("--non-interactive requires --from SOURCE")
	}
	if !result.nonInteractive && result.source != "" {
		return result, fmt.Errorf("--from SOURCE requires --non-interactive")
	}
	return result, nil
}

func parseConfigValidateArguments(args []string) (string, error) {
	if len(args) == 0 {
		return "", nil
	}
	if len(args) == 1 && strings.HasPrefix(args[0], "--file=") {
		value := strings.TrimPrefix(args[0], "--file=")
		if value == "" {
			return "", fmt.Errorf("--file requires a value")
		}
		return value, nil
	}
	if len(args) == 2 && args[0] == "--file" && args[1] != "" {
		return args[1], nil
	}
	return "", fmt.Errorf("config validate accepts only --file FILE")
}

func configInitUsageError(err error) *app.Error {
	return &app.Error{Code: "UPMCTL_USAGE", Message: err.Error(), Remediation: "usage: upmctl config init --file FILE --from SOURCE --non-interactive", ExitCode: 2}
}

func configValidateUsageError(err error) *app.Error {
	return &app.Error{Code: "UPMCTL_USAGE", Message: err.Error(), Remediation: "usage: upmctl config validate [--file FILE]", ExitCode: 2}
}

func (c *CLI) interactiveConfigInitUnavailable(opts options) int {
	terminal, err := c.openTTY()
	if err != nil {
		return c.writeError(opts, &app.Error{Code: "UPMCTL_INTERACTIVE_REQUIRED", Message: "config init interactive mode requires the local controlling terminal", Remediation: "use config init --file FILE --from SOURCE --non-interactive, or rerun from a local human terminal once the wizard is available", ExitCode: 2})
	}
	_ = terminal.Close()
	return c.writeError(opts, &app.Error{Code: "UPMCTL_NOT_IMPLEMENTED", Message: "config init interactive wizard is not available in the current Phase 3b slice", Remediation: "use config init --file FILE --from SOURCE --non-interactive", ExitCode: 3})
}

func textConfigInitResult(writer io.Writer, value any) error {
	result := value.(app.ConfigInitResult)
	if _, err := fmt.Fprintf(writer, "Disposition: %s\nPath:        %s\nDigest:      %s\n", result.Disposition, result.Path, result.ConfigDigest); err != nil {
		return err
	}
	return writeConfigSummary(writer, result.Summary, result.SecretReferences)
}

func textEnvironmentConfigValidation(writer io.Writer, value any) error {
	result := value.(app.EnvironmentConfigValidation)
	if _, err := fmt.Fprintf(writer, "Path:        %s\nValid:       %t\n", result.Path, result.Valid); err != nil {
		return err
	}
	if result.Valid {
		if _, err := fmt.Fprintf(writer, "Digest:      %s\n", result.ConfigDigest); err != nil {
			return err
		}
	}
	for _, check := range result.Checks {
		if _, err := fmt.Fprintf(writer, "Check:       %-10s %-11s %s\n", check.Group, check.Status, check.Message); err != nil {
			return err
		}
	}
	for _, finding := range result.Findings {
		if _, err := fmt.Fprintf(writer, "Finding:     [%s] %s: %s\n", finding.Code, finding.Field, finding.Message); err != nil {
			return err
		}
	}
	if result.Summary != nil {
		return writeConfigSummary(writer, *result.Summary, result.SecretReferences)
	}
	return nil
}

func writeConfigSummary(writer io.Writer, summary app.ConfigSummary, references []app.SecretReferenceView) error {
	if _, err := fmt.Fprintf(writer, "Environment: %s\nTopology:    %d nodes\nResources:   %d CPU / %d MiB\nData disks:  %d GiB\nNetwork:     %s\nCNI:         %s\nKubernetes:  %s\n", summary.EnvironmentID, summary.NodeCount, summary.TotalCPU, summary.TotalMemoryMiB, summary.TotalDataDiskGiB, summary.NetworkMode, summary.CNI, summary.KubernetesVersion); err != nil {
		return err
	}
	for _, reference := range references {
		if _, err := fmt.Fprintf(writer, "Secret ref:  %s %s key=%s file=%s\n", reference.Field, reference.Provider, reference.Key, reference.PathBasename); err != nil {
			return err
		}
	}
	return nil
}
