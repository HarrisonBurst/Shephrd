package execution

import (
	"strings"

	"shephrd/internal/fault"
	"shephrd/internal/gitcmd"
)

type UpdateBranchRequest struct {
	Repo   string `json:"repo"`
	Remote string `json:"remote"`
	Branch string `json:"branch"`
	Target string `json:"target"`
	Old    string `json:"old"`
	Commit string `json:"commit"`
}

func checkReviewRefs(req UpdateBranchRequest, head string) error {
	if err := checkPushOrigin(req.Repo, req.Remote); err != nil {
		return err
	}
	ref, base := "refs/heads/"+req.Branch, "refs/heads/"+req.Target
	for _, r := range []string{ref, base} {
		if _, err := gitcmd.Run(req.Repo, "check-ref-format", r); err != nil {
			return fault.New("landing_failed", "invalid review head or base")
		}
	}
	if ref == base || !objectID.MatchString(head) {
		return fault.New("landing_failed", "invalid review head or base")
	}
	out, err := gitcmd.Run(req.Repo, "ls-remote", "--refs", "origin", ref, base)
	if err != nil {
		return fault.New("landing_failed", "cannot inspect review head and base on origin: %v", err)
	}
	var haveHead, haveBase bool
	for _, line := range strings.Split(out, "\n") {
		sha, name, _ := strings.Cut(line, "\t")
		switch name {
		case ref:
			haveHead = sha == head
		case base:
			haveBase = objectID.MatchString(sha)
		}
	}
	if !haveHead || !haveBase {
		return fault.New("landing_failed", "%s no longer has the expected head or %s is missing on origin", ref, base)
	}
	return nil
}

func checkUpdateBranch(req UpdateBranchRequest) error {
	if !objectID.MatchString(req.Commit) || req.Commit == req.Old {
		return fault.New("landing_failed", "review update requires a new full sealed commit")
	}
	if err := checkReviewRefs(req, req.Old); err != nil {
		return err
	}
	sealed, err := gitcmd.Run(req.Repo, "--no-replace-objects", "rev-parse", "--verify", req.Commit+"^{commit}")
	if err != nil || sealed != req.Commit {
		return fault.New("landing_failed", "the review seal is not a local commit")
	}
	ref := "refs/heads/" + req.Branch
	if _, err := gitcmd.Run(req.Repo, "--no-replace-objects", "merge-base", "--is-ancestor", req.Commit, ref); err != nil {
		return fault.New("landing_failed", "the review seal is not retained on %s", ref)
	}
	if _, err := gitcmd.Run(req.Repo, "--no-replace-objects", "merge-base", "--is-ancestor", req.Old, req.Commit); err != nil {
		return fault.New("landing_failed", "the review seal is not a strict fast-forward of the published head")
	}
	return nil
}

func updateBranch(req UpdateBranchRequest) error {
	if err := checkUpdateBranch(req); err != nil {
		return err
	}
	ref := "refs/heads/" + req.Branch
	out, err := gitcmd.Run(req.Repo, "--no-replace-objects", "-c", "remote.origin.mirror=false",
		"push", "--porcelain", "--no-follow-tags", "--recurse-submodules=no", "--force-with-lease="+ref+":"+req.Old,
		"origin", req.Commit+":"+ref)
	if err != nil {
		return fault.New("landing_failed", "updating %s: %v", ref, err)
	}
	for _, line := range strings.Split(out, "\n") {
		status, fields, _ := strings.Cut(line, "\t")
		refs, _, _ := strings.Cut(fields, "\t")
		_, target, _ := strings.Cut(refs, ":")
		if status == " " && target == ref {
			return nil
		}
	}
	return fault.New("landing_failed", "push did not confirm a fast-forward of %s", ref)
}
