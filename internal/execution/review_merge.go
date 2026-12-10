package execution

import (
	"errors"
	"os/exec"
	"strings"

	"shephrd/internal/fault"
	"shephrd/internal/gitcmd"
)

type ReviewMergeRequest struct {
	Repo, Target, Base, Old, Commit, Carrier string
}

func checkOldReviewMerge(req ReviewMergeRequest) error {
	unproven := fault.New("not_proven", "cannot establish that the merge excluded the review update")
	for _, id := range []string{req.Base, req.Old, req.Commit, req.Carrier} {
		if !objectID.MatchString(id) {
			return unproven
		}
	}
	tip, err := branchTip(req.Repo, req.Target)
	if err != nil || !isAncestor(req.Repo, req.Carrier, tip) {
		return unproven
	}
	_, err = gitcmd.Run(req.Repo, "--no-replace-objects", "merge-base", "--is-ancestor", req.Commit, req.Carrier)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return unproven
	}
	raw, err := gitcmd.Run(req.Repo, "--no-replace-objects", "rev-list", "--parents", "-n", "1", req.Carrier)
	if err != nil {
		return unproven
	}
	parents := strings.Fields(raw)
	if len(parents) == 3 && parents[2] == req.Old {
		return nil
	}
	old := DeltaRequest{Repo: req.Repo, Branch: req.Target, Base: req.Base, Commit: req.Old, Carrier: req.Carrier}
	new := old
	new.Commit = req.Commit
	if _, err := ProveDelta(old); err != nil {
		return unproven
	}
	diff, err := compareDelta(new)
	if err != nil || diff.ExpectedTree == diff.CarrierTree {
		return unproven
	}
	return nil
}
