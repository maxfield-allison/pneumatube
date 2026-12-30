package runner

import "context"

// Executor runs one script and returns its outcome. Supervisor runs it in a local process and
// remote.Client in a runner service, so a caller picks one without any other change. Execute
// returns a Go error only when nothing could be attempted; a script that fails, times out or
// kills its runner is an ordinary Result with OK false.
type Executor interface {
	Execute(ctx context.Context, req Request) (Result, error)
}

var _ Executor = (*Supervisor)(nil)

// Precheck applies the checks Execute makes before it starts anything. It returns an error
// wrapping ErrInvalidRequest for a request the caller must fix. For code that cannot be run it
// returns the failed Result to hand back and rejected true. An Executor that runs the script
// elsewhere calls it first, so a refusal reads the same wherever the script would have run.
func Precheck(req Request) (failed Result, rejected bool, err error) {
	if err := validateRequest(req); err != nil {
		return Result{}, false, err
	}
	failed, rejected = checkCode(req.Code, req.Limits.WithDefaults())
	return failed, rejected, nil
}
