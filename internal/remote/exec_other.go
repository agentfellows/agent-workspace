//go:build !linux

package remote

import "errors"

func execWithoutNewRights(string, []string) error {
	return errors.New("only a Linux sandbox can start the agent's commands")
}
