package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestApplePolishFailureEnvelope(t *testing.T) {
	dir := t.TempDir()
	// A protocol peer echoes only the request envelope. Deliberately mismatched
	// IDs must not be trusted, even when their code resembles a known failure.
	script := `#!/usr/bin/python3
import json, os, sys
for line in sys.stdin:
    req=json.loads(line)
    out={k:req[k] for k in ("protocolVersion","generation","id")}
    if req["op"]=="handshake":
        out.update(success=True,result={"helper":"apple-foundation-models","maximumMessageBytes":262144})
    else:
        code=os.environ["SPEAKSLOW_FIXTURE_MODEL_ERROR"]
        if code=="wrong-identity":
            out["id"]="other"
            code="timeout"
        out.update(success=False,code=code)
    print(json.dumps(out),flush=True)
`
	mustOK(t, os.WriteFile(filepath.Join(dir, "apple-foundation-models"), []byte(script), 0700))
	for _, tc := range []struct {
		code string
		want error
	}{
		{"output_over_limit", errPolishIncomplete}, {"guardrail_violation", errPolishIncomplete},
		{"refusal", errPolishIncomplete}, {"timeout", errPolishTimeout}, {"wrong-identity", nil},
	} {
		t.Setenv("SPEAKSLOW_FIXTURE_MODEL_ERROR", tc.code)
		got, err := applePolish(context.Background(), dir, "fixture", "合成輸入")
		if got != "" || err == nil {
			t.Fatal("incomplete helper returned usable text")
		}
		if tc.want != nil && !errors.Is(err, tc.want) {
			t.Fatal("lost explicit helper failure")
		}
		if tc.want == nil && errors.Is(err, errPolishTimeout) {
			t.Fatal("accepted an unrelated envelope")
		}
	}
}
