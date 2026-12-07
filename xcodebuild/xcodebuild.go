package xcodebuild

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/bitrise-io/go-utils/v2/command"
	"github.com/bitrise-io/go-utils/v2/log"
	"github.com/bitrise-io/go-utils/v2/pathutil"
	"github.com/bitrise-io/go-xcode/v2/destination"
	"github.com/bitrise-io/go-xcode/v2/xcodecommand"
)

type Xcodebuild interface {
	TestWithoutBuilding(xctestrun string, onlyTesting, skipTesting []string, destination destination.Device, testRepetitionMode string, maximumTestRepetitions int, relaunchTestsForEachRepetition bool, options xcodecommand.Options) (string, error)
}

type xcodebuild struct {
	logger         log.Logger
	commandFactory command.Factory
	pathProvider   pathutil.PathProvider
	pathChecker    pathutil.PathChecker

	optionDiagnosticsLogged *bool // the step retries the test run with the same options
}

func New(logger log.Logger, commandFactory command.Factory, pathProvider pathutil.PathProvider, pathChecker pathutil.PathChecker) Xcodebuild {
	return xcodebuild{
		commandFactory:          commandFactory,
		logger:                  logger,
		pathProvider:            pathProvider,
		pathChecker:             pathChecker,
		optionDiagnosticsLogged: new(bool),
	}
}

func (x xcodebuild) TestWithoutBuilding(xctestrun string, onlyTesting, skipTesting []string, destination destination.Device, testRepetitionMode string, maximumTestRepetitions int, relaunchTestsForEachRepetition bool, opts xcodecommand.Options) (string, error) {
	logFile, err := x.createXcodebuildLogFile()
	if err != nil {
		return "", err
	}
	defer func() {
		if err := logFile.Close(); err != nil {
			x.logger.Warnf("Failed to open xcodebuild log file: %s", err)
		}
	}()

	outputWriter := io.MultiWriter(os.Stdout, logFile)

	outputDir, err := x.createTestOutputDir(xctestrun)
	if err != nil {
		return "", err
	}

	cmd, err := xcodecommand.TestWithoutBuilding(xcodecommand.TestWithoutBuildingParams{
		XCTestRun:                      xctestrun,
		Destination:                    destination.XcodebuildDestination(),
		ResultBundlePath:               outputDir,
		TestRepetitionMode:             xcodecommand.TestRepetitionMode(testRepetitionMode),
		MaximumTestRepetitions:         maximumTestRepetitions,
		RelaunchTestsForEachRepetition: relaunchTestsForEachRepetition,
		OnlyTesting:                    onlyTesting,
		SkipTesting:                    skipTesting,
		AdditionalOptions:              opts,
	})
	if err != nil {
		return "", err
	}
	x.logOptionDiagnostics(cmd)

	xcodebuildCmd := cmd.Create(x.commandFactory, &command.Opts{
		Stdout: outputWriter,
		Stderr: outputWriter,
		Env:    []string{"NSUnbufferedIO=YES"},
	})

	x.logger.TDonef(xcodebuildCmd.PrintableCommandArgs())
	xcodebuildErr := xcodebuildCmd.Run()

	return x.handleError(xcodebuildErr, outputDir, logFile)
}

// logOptionDiagnostics logs what the command found in xcodebuild_options, once: the
// parser's findings were logged with the inputs, and a retry rebuilds the same command.
func (x xcodebuild) logOptionDiagnostics(cmd xcodecommand.Command) {
	if x.optionDiagnosticsLogged != nil {
		if *x.optionDiagnosticsLogged {
			return
		}
		*x.optionDiagnosticsLogged = true
	}
	LogOptionDiagnostics(x.logger, cmd.Diagnostics())
}

// LogOptionDiagnostics reports findings about the xcodebuild_options input: the parser's
// when the inputs are read, the test command's when it is assembled. A finding is a note
// when the command line does what the user meant, and a warning when xcodebuild accepts
// the option and does something else with it.
func LogOptionDiagnostics(logger log.Logger, diagnostics []xcodecommand.Diagnostic) {
	for _, d := range diagnostics {
		if d.Informational {
			logger.Infof("xcodebuild_options: %s", d)
		} else {
			logger.Warnf("xcodebuild_options: %s", d)
		}
	}
}

func (x xcodebuild) createXcodebuildLogFile() (*os.File, error) {
	tempDir, err := x.pathProvider.CreateTempDir("xcodebuild")
	if err != nil {
		return nil, err
	}

	return os.Create(path.Join(tempDir, "test-without-building.log"))
}

func (x xcodebuild) createTestOutputDir(xctestrun string) (string, error) {
	tempDir, err := x.pathProvider.CreateTempDir("TestOutput")
	if err != nil {
		return "", err
	}

	fileName := strings.TrimSuffix(filepath.Base(xctestrun), filepath.Ext(xctestrun))
	return path.Join(tempDir, fmt.Sprintf("Test-%s.xcresult", fileName)), nil
}

func (x xcodebuild) handleError(xcodebuildErr error, outputDir string, logFile *os.File) (string, error) {
	empty, err := isDirEmpty(outputDir)
	if err != nil {
		x.logger.Warnf("Failed to check if test result bundle is empty: %s", err)
	}
	if empty {
		outputDir = ""
	}

	if xcodebuildErr != nil {
		var exerr *exec.ExitError
		if errors.As(xcodebuildErr, &exerr) {
			_, err = logFile.Seek(0, 0)
			if err != nil {
				x.logger.Warnf("Failed to seek xcodebuild log file: %s", err)
			}

			log, err := io.ReadAll(logFile)
			if err != nil {
				x.logger.Warnf("Failed to open xcodebuild log file: %s", err)
			}

			return outputDir, &XcodebuildError{
				Reason: fmt.Sprintf("failing tests (exit status %v)", exerr.ExitCode()),
				Err:    xcodebuildErr,
				Log:    string(log),
			}
		}

		return outputDir, fmt.Errorf("test execute failed: %w", xcodebuildErr)
	}

	return outputDir, nil
}

func isDirEmpty(name string) (bool, error) {
	f, err := os.Open(name)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}

		return false, err
	}
	defer f.Close()

	_, err = f.Readdir(1)

	if err == io.EOF {
		return true, nil
	}
	return false, err
}
