package coordination

import "errors"

type Scope struct{ Task, Request int64 }

var ErrPending = errors.New("coordination checks not satisfied")
