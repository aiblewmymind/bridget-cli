package agent

import "github.com/aiblewmymind/bridget-cli/internal/exec"

func bsyncReadOnly() exec.Result { return exec.Result{ReadOnly: true} }
