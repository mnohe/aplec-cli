package core

import (
	"context"
	"fmt"
	"strings"
)

func remoteReconciliationTag(ctx context.Context, root, remote string, env []string) (string, error) {
	raw, err := gitRun(ctx, root, gitOptions{Env: env}, "ls-remote", "--refs", remote, ReconciliationRef)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return "", nil
	}
	if len(fields) != 2 || fields[1] != ReconciliationRef || !validRecoveryCommit(fields[0]) {
		return "", fmt.Errorf("invalid remote reconciliation ref")
	}
	return fields[0], nil
}

// Updating a movable reconciliation tag uses a lease; the authority branch
// remains fast-forward-only. The remote must support atomic ref publication.
func pushSpecificationRefs(ctx context.Context, root, remote, target, commit, tag string, env []string) error {
	upstream, err := remoteReconciliationTag(ctx, root, remote, env)
	if err != nil {
		return err
	}
	if upstream != "" && tag == "" {
		return fmt.Errorf("fetch the upstream reconciliation tag before publishing")
	}
	if tag != "" {
		if _, err = gitRun(context.Background(), root, gitOptions{}, "merge-base", "--is-ancestor", tag, commit); err != nil {
			return fmt.Errorf("local reconciliation tag is outside authority history")
		}
		if upstream != "" && upstream != tag {
			if _, err = gitRun(context.Background(), root, gitOptions{}, "merge-base", "--is-ancestor", upstream, tag); err != nil {
				return fmt.Errorf("upstream reconciliation tag cannot be moved backwards or across histories")
			}
		}
	}
	args := []string{"push", "--porcelain", "--atomic"}
	if tag != "" {
		args = append(args, "--force-with-lease="+ReconciliationRef+":"+upstream)
	}
	args = append(args, remote, commit+":"+target)
	if tag != "" {
		args = append(args, tag+":"+ReconciliationRef)
	}
	_, err = gitRun(ctx, root, gitOptions{Env: env}, args...)
	return err
}

func fetchSpecificationRefs(ctx context.Context, root, remote, target, ref string, env []string) (string, error) {
	tag, err := remoteReconciliationTag(ctx, root, remote, env)
	if err != nil {
		return "", err
	}
	args := []string{"fetch", "--no-tags", remote, target + ":" + ref}
	if tag != "" {
		args = append(args, ReconciliationRef+":"+ref+"-reconciled")
	}
	if _, err = gitRun(ctx, root, gitOptions{Env: env}, args...); err != nil {
		return "", err
	}
	if tag != "" {
		tag, err = gitText(context.Background(), root, "rev-parse", "--verify", ref+"-reconciled")
		if err != nil {
			return "", err
		}
		kind, e := gitText(context.Background(), root, "cat-file", "-t", tag)
		if e != nil || kind != "commit" {
			return "", fmt.Errorf("remote reconciliation tag must be lightweight and point to a commit")
		}
		if _, e = gitRun(context.Background(), root, gitOptions{}, "merge-base", "--is-ancestor", tag, ref); e != nil {
			return "", fmt.Errorf("remote reconciliation tag is outside its authority history")
		}
	}
	return tag, nil
}

func publishSyncedRefs(root, tip, local, tag, oldTag string) error {
	if oldTag != "" && tag == "" {
		return fmt.Errorf("upstream removed an existing reconciliation tag; explicit review required")
	}
	if oldTag != "" && tag != oldTag {
		if _, err := gitRun(context.Background(), root, gitOptions{}, "merge-base", "--is-ancestor", oldTag, tag); err != nil {
			return fmt.Errorf("upstream reconciliation tag cannot move local accounting backwards or across histories")
		}
	}
	transaction := "start\nupdate " + AuthorityRef + " " + tip + " " + local + "\n"
	if tag != "" {
		previous := oldTag
		if previous == "" {
			previous = strings.Repeat("0", len(tip))
		}
		transaction += "update " + ReconciliationRef + " " + tag + " " + previous + "\n"
	}
	transaction += "prepare\ncommit\n"
	_, err := gitRun(context.Background(), root, gitOptions{Input: []byte(transaction)}, "update-ref", "--no-deref", "--stdin")
	return err
}
