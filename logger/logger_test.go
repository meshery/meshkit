package logger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	meshkitError "github.com/meshery/meshkit/errors"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
)

var mError = meshkitError.New(
	"code",
	meshkitError.Alert,
	[]string{"short test error occurred"},
	[]string{"long test error occurred in the function X when doing Y"},
	[]string{"the probable cause of the error is Z"},
	[]string{"try doing A, B, or C to remediate the error"},
)

func TestLogger_Info_Debug_Warn_Error_Fatal(t *testing.T) {
	var outBuffer, errBuffer bytes.Buffer
	opts := Options{
		Format:           TerminalLogFormat,
		LogLevel:         int(logrus.DebugLevel),
		EnableCallerInfo: false,
	}
	log, err := New("testapp", opts)
	assert.NoError(t, err)
	l := log.(*Logger)

	// Redirect output for testing
	l.UpdateLogOutput(&outBuffer)
	l.UpdateErrorLogOutput(&errBuffer)

	l.Info("info message")
	assert.Contains(t, outBuffer.String(), "info message")
	outBuffer.Reset()

	l.Infof("infof %s", "message")
	assert.Contains(t, outBuffer.String(), "infof message")
	outBuffer.Reset()

	l.Debug("debug message")
	assert.Contains(t, outBuffer.String(), "debug message")
	outBuffer.Reset()

	l.Debugf("debugf %s", "message")
	assert.Contains(t, outBuffer.String(), "debugf message")
	outBuffer.Reset()

	l.Warn(errors.New("warn error"))
	assert.Contains(t, outBuffer.String(), "warn error")
	outBuffer.Reset()

	l.Warnf("warnf %s", "message")
	assert.Contains(t, outBuffer.String(), "warnf message")
	outBuffer.Reset()

	l.Error(errors.New("error message"))
	assert.Contains(t, errBuffer.String(), "error message")
	errBuffer.Reset()

	l.Errorf("errorf %s", "message")
	assert.Contains(t, errBuffer.String(), "errorf message")
	errBuffer.Reset()
}

func TestLogger_SetLevel_GetLevel(t *testing.T) {
	opts := Options{
		Format:           TerminalLogFormat,
		LogLevel:         int(logrus.InfoLevel),
		EnableCallerInfo: false,
	}
	log, err := New("testapp", opts)
	assert.NoError(t, err)
	l := log.(*Logger)

	l.SetLevel(logrus.WarnLevel)
	assert.Equal(t, logrus.WarnLevel, l.GetLevel())
}

func TestLogger_SeparateOutputs(t *testing.T) {
	var output, errorOutput bytes.Buffer
	log, err := New("testapp", Options{
		Format:      TerminalLogFormat,
		LogLevel:    int(logrus.InfoLevel),
		Output:      &output,
		ErrorOutput: &errorOutput,
	})
	if err != nil {
		t.Fatal(err)
	}

	log.Info("info message")
	log.Error(errors.New("error message"))

	assert.Equal(t, "info message\n", output.String())
	assert.Equal(t, "error message\n", errorOutput.String())
}

func TestLogger_ErrorOutputDefaultsToOutput(t *testing.T) {
	var output bytes.Buffer
	log, err := New("testapp", Options{
		Format:   TerminalLogFormat,
		LogLevel: int(logrus.InfoLevel),
		Output:   &output,
	})
	if err != nil {
		t.Fatal(err)
	}

	log.Info("info message")
	log.Error(errors.New("error message"))

	assert.Equal(t, "info message\nerror message\n", output.String())
}

func TestLogger_UpdateLogOutput(t *testing.T) {
	opts := Options{
		Format:           TerminalLogFormat,
		LogLevel:         int(logrus.InfoLevel),
		EnableCallerInfo: false,
	}
	log, err := New("testapp", opts)
	assert.NoError(t, err)
	l := log.(*Logger)

	var buf bytes.Buffer
	l.UpdateLogOutput(&buf)
	l.Info("output test")
	assert.Contains(t, buf.String(), "output test")
}

func TestLogger_UpdateErrorLogOutput(t *testing.T) {
	opts := Options{
		Format:           TerminalLogFormat,
		LogLevel:         int(logrus.InfoLevel),
		EnableCallerInfo: false,
	}
	log, err := New("testapp", opts)
	assert.NoError(t, err)
	l := log.(*Logger)

	var buf bytes.Buffer
	l.UpdateErrorLogOutput(&buf)
	l.Error(errors.New("error output test"))
	assert.Contains(t, buf.String(), "error output test")
}

func TestTerminalFormatter_Format(t *testing.T) {
	formatter := &TerminalFormatter{}
	entry := &logrus.Entry{
		Message: "test message",
		Data:    logrus.Fields{},
	}
	b, err := formatter.Format(entry)
	assert.NoError(t, err)
	assert.Contains(t, string(b), "test message")

	entry.Data["caller"] = "main.go:10"
	b, err = formatter.Format(entry)
	assert.NoError(t, err)
	assert.Contains(t, string(b), "[main.go:10] test message")
}

func TestLogger_ErrorSeverity(t *testing.T) {
	for _, tt := range []struct {
		name     string
		err      error
		level    logrus.Level
		severity meshkitError.Severity
	}{
		{"graded None", &meshkitError.Error{Severity: meshkitError.None}, logrus.WarnLevel, meshkitError.None},
		{"wrapped None", fmt.Errorf("wrapped: %w", &meshkitError.ErrorV2{Severity: meshkitError.None}), logrus.WarnLevel, meshkitError.None},
		{"unset severity", &meshkitError.Error{}, logrus.ErrorLevel, meshkitError.Emergency},
		{"plain error", errors.New("plain"), logrus.ErrorLevel, meshkitError.None},
		{"loud severity", &meshkitError.Error{Severity: meshkitError.Fatal}, logrus.ErrorLevel, meshkitError.Fatal},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var output, errorOutput bytes.Buffer
			log, err := New("testapp", Options{
				Format:      JsonLogFormat,
				LogLevel:    int(logrus.InfoLevel),
				Output:      &output,
				ErrorOutput: &errorOutput,
			})
			if err != nil {
				t.Fatal(err)
			}

			log.Error(tt.err)

			assert.Empty(t, output.String())
			var entry struct {
				Level    string                `json:"level"`
				Severity meshkitError.Severity `json:"severity"`
			}
			if err := json.Unmarshal(errorOutput.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			assert.Equal(t, tt.level.String(), entry.Level)
			assert.Equal(t, tt.severity, entry.Severity)
		})
	}
}

func TestLogger_Error_MeshkitError(t *testing.T) {
	opts := Options{
		Format:           TerminalLogFormat,
		LogLevel:         int(logrus.InfoLevel),
		EnableCallerInfo: false,
	}
	log, err := New("testapp", opts)
	assert.NoError(t, err)
	l := log.(*Logger)

	var buf bytes.Buffer
	l.UpdateErrorLogOutput(&buf)

	l.Error(mError)
	assert.Contains(t, buf.String(), "short test error occurred")
	assert.Contains(t, buf.String(), "long test error occurred in the function X when doing Y")
	assert.Contains(t, buf.String(), "the probable cause of the error is Z")
	assert.Contains(t, buf.String(), "try doing A, B, or C to remediate the error")
}

func TestLoggerIntegration_FileOutput(t *testing.T) {
	tmpDir := os.TempDir()
	logFile := filepath.Join(tmpDir, "meshkit_logger_integration.log")
	f, err := os.Create(logFile)
	assert.NoError(t, err)
	defer func() {
		_ = f.Close()
		_ = os.Remove(logFile)
	}()

	logger, err := New("testapp", Options{
		Format:           TerminalLogFormat,
		LogLevel:         int(logrus.InfoLevel),
		EnableCallerInfo: false,
		Output:           f,
	})
	assert.NoError(t, err)

	msg := "integration test log entry"
	logger.Info(msg)

	err = f.Sync()
	assert.NoError(t, err)

	data, err := os.ReadFile(logFile)
	assert.NoError(t, err)
	assert.Contains(t, string(data), msg)

	logger.Error(mError)

	err = f.Sync()
	assert.NoError(t, err)

	data, err = os.ReadFile(logFile)
	assert.NoError(t, err)
	assert.Contains(t, string(data), "short test error occurred")
	assert.Contains(t, string(data), "long test error occurred in the function X when doing Y")
	assert.Contains(t, string(data), "the probable cause of the error is Z")
	assert.Contains(t, string(data), "try doing A, B, or C to remediate the error")
}

var mErrorV3 = meshkitError.NewV3(
	"code",
	meshkitError.Alert,
	[]string{"short v3 error"},
	[]string{"long v3 error"},
	[]meshkitError.Cause{{
		ID:          "service-not-running",
		Description: "The service is not running.",
		Remediations: []meshkitError.Remediation{
			{ID: "start-service", Description: "Start the service.", Action: "service.start", ActionPolicy: meshkitError.RequiresApproval},
		},
	}},
)

func TestLogger_Error_JSONFormat_NestedCauses(t *testing.T) {
	log, err := New("testapp", Options{Format: JsonLogFormat, LogLevel: int(logrus.InfoLevel)})
	assert.NoError(t, err)
	l := log.(*Logger)

	var buf bytes.Buffer
	l.UpdateErrorLogOutput(&buf)
	l.Error(mErrorV3)

	var entry map[string]any
	assert.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	assert.Equal(t, "The service is not running.", entry["probable-cause"])
	assert.Equal(t, "Start the service.", entry["suggested-remediation"])
	causes, ok := entry["probable-causes"].([]any)
	if assert.True(t, ok, "probable-causes is not a nested JSON array: %v", entry["probable-causes"]) {
		cause := causes[0].(map[string]any)
		assert.Equal(t, "service-not-running", cause["id"])
		rem := cause["remediations"].([]any)[0].(map[string]any)
		assert.Equal(t, "requiresApproval", rem["actionPolicy"])
		assert.Equal(t, "service.start", rem["action"])
	}

	// A flat errors.New error logs no probable-causes field.
	buf.Reset()
	l.Error(mError)
	entry = nil
	assert.NoError(t, json.Unmarshal(buf.Bytes(), &entry))
	_, present := entry["probable-causes"]
	assert.False(t, present)
}

func TestLogger_Warn_TextFormat_NestedCausesAsJSON(t *testing.T) {
	log, err := New("testapp", Options{Format: SyslogLogFormat, LogLevel: int(logrus.InfoLevel)})
	assert.NoError(t, err)
	l := log.(*Logger)

	var buf bytes.Buffer
	l.UpdateLogOutput(&buf)
	l.Warn(mErrorV3)
	assert.Contains(t, buf.String(), `\"id\":\"service-not-running\"`)
}
