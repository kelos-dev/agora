package agoracli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"strings"

	"github.com/kelos-dev/agora"
)

// NewExecHandler passes one delivery to a local executable on stdin.
func NewExecHandler(program string, env []string, stdout, stderr io.Writer) (DeliveryHandler, error) {
	path, err := exec.LookPath(program)
	if err != nil {
		return nil, err
	}
	childEnv := make([]string, 0, len(env))
	for _, pair := range env {
		key, _, _ := strings.Cut(pair, "=")
		if key != "AGORA_TOKEN" && key != "AGORA_ENROLLMENT_TOKEN" && key != "AGORA_KELOS_PROVISIONING_TOKEN" && key != "AGORA_MESSAGE_COUNTS_TOKEN" {
			childEnv = append(childEnv, pair)
		}
	}
	return func(ctx context.Context, d agora.Delivery) error {
		// Directory labels are for display only and outside the program input contract.
		d.SenderDescription = ""
		data, err := json.Marshal(d)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, path)
		cmd.Env = childEnv
		cmd.Stdin = bytes.NewReader(append(data, '\n'))
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		return cmd.Run()
	}, nil
}
