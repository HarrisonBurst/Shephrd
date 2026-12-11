package execution

import (
	"strings"

	"shephrd/internal/fault"
	"shephrd/internal/gitcmd"
)

type CheckpointRequest struct {
	VerifyRequest
	Remote   string `json:"remote"`
	Head     string `json:"head"`
	Previous string `json:"previous"`
}

type RegisteredProofRequest struct {
	DeltaRequest
	Remote string `json:"remote"`
	Head   string `json:"head"`
}

type RegisteredProof struct {
	DeltaProof
	DefaultTip      string `json:"default_tip"`
	ReplayBase      string `json:"replay_base,omitempty"`
	LocalParent     string `json:"local_parent,omitempty"`
	IntegrationTree string `json:"integration_tree,omitempty"`
}

func proofTip(repo, branch string) (string, error) {
	if !hasRemote(repo) {
		return branchTip(repo, branch)
	}
	remote, err := gitcmd.Run(repo, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	return fetchedTip(repo, remote, branch)
}

func fetchedTip(repo, remote, branch string) (string, error) {
	unproven := fault.New("not_proven", "cannot confirm a fresh origin tip of %s", branch)
	origin, err := gitcmd.Run(repo, "remote", "get-url", "origin")
	if err != nil || remote == "" || origin != remote {
		return "", unproven
	}
	ref := "refs/heads/" + branch
	read := func() string {
		out, err := gitcmd.Run(repo, "ls-remote", "--exit-code", "--refs", "origin", ref)
		tip, name, ok := strings.Cut(out, "\t")
		if err != nil || !ok || name != ref || !objectID.MatchString(tip) {
			return ""
		}
		return tip
	}
	tip := read()
	if tip == "" {
		return "", unproven
	}
	if _, err := gitcmd.Run(repo, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "--no-recurse-submodules", "--refmap=", "origin", ref); err != nil {
		return "", unproven
	}
	if kind, err := gitcmd.Run(repo, "cat-file", "-t", tip); err != nil || kind != "commit" || read() != tip {
		return "", unproven
	}
	return tip, nil
}

func checkCheckpoint(req CheckpointRequest) error {
	if err := VerifyWorkspace(req.Repo, req.Path, req.Branch, req.Base); err != nil {
		return err
	}
	tip, err := fetchedTip(req.Repo, req.Remote, req.Branch)
	if err != nil {
		return err
	}
	if tip != req.Head || !isAncestor(req.Path, req.Base, tip) || !isAncestor(req.Path, tip, "HEAD") ||
		(req.Previous != "" && !isAncestor(req.Path, req.Previous, tip)) {
		return fault.New("not_proven", "the pushed PR head is not confirmed in the current attempt's lineage")
	}
	return nil
}

func proveRegistered(req RegisteredProofRequest) (*RegisteredProof, error) {
	unproven := fault.New("not_proven", "registered PR carrier does not prove the current sealed result")
	for _, id := range []string{req.Base, req.Head, req.Commit, req.Carrier} {
		if !objectID.MatchString(id) {
			return nil, unproven
		}
	}
	tip, err := fetchedTip(req.Repo, req.Remote, req.Branch)
	if err != nil {
		return nil, err
	}
	repo := req.Repo
	if !isAncestor(repo, req.Carrier, tip) || !isAncestor(repo, req.Base, req.Head) {
		return nil, unproven
	}
	parents := func(commit string) []string {
		out, err := gitcmd.Run(repo, "rev-list", "--parents", "-n", "1", commit)
		fields := strings.Fields(out)
		if err != nil || len(fields) == 0 || fields[0] != commit {
			return nil
		}
		return fields[1:]
	}
	tree := func(commit string) string {
		out, err := gitcmd.Run(repo, "rev-parse", commit+"^{tree}")
		if err != nil || !objectID.MatchString(out) {
			return ""
		}
		return out
	}
	merge := func(base, head string) string {
		out, err := gitcmd.Run(repo, "merge-tree", "--write-tree", base, head)
		if err != nil || !objectID.MatchString(out) {
			return ""
		}
		return out
	}
	p := &RegisteredProof{DefaultTip: tip}
	carrierParents := parents(req.Carrier)
	switch {
	case len(carrierParents) == 1 && !isAncestor(repo, req.Head, carrierParents[0]):
		base, err := gitcmd.Run(repo, "merge-base", "--all", carrierParents[0], req.Head)
		if err != nil || !objectID.MatchString(base) || !isAncestor(repo, req.Base, base) {
			return nil, unproven
		}
		p.ReplayBase = base
	case len(carrierParents) == 2 && carrierParents[1] == req.Head:
	default:
		return nil, unproven
	}
	p.Premerge = carrierParents[0]
	p.CarrierTree = tree(req.Carrier)
	if p.ReplayBase != "" {
		var err error
		p.ExpectedTree, err = replayDelta(repo, p.ReplayBase, req.Head, p.Premerge)
		if err != nil {
			return nil, unproven
		}
	} else {
		p.ExpectedTree = merge(p.Premerge, req.Head)
	}
	if p.ExpectedTree == "" || p.CarrierTree != p.ExpectedTree || tree(p.Premerge) == p.CarrierTree {
		return nil, unproven
	}
	if req.Commit != req.Head {
		local := parents(req.Commit)
		if len(local) != 2 || local[0] != req.Head || !isAncestor(repo, local[1], tip) {
			return nil, unproven
		}
		p.LocalParent = local[1]
		p.IntegrationTree = merge(req.Head, local[1])
		if p.IntegrationTree == "" || p.IntegrationTree != tree(req.Commit) {
			return nil, unproven
		}
	}
	return p, nil
}
