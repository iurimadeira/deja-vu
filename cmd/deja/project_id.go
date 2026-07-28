package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/vshulcz/deja-vu/internal/projectid"
)

func cmdProjectID(_ string, args []string) error {
	jsonOut := false
	var path string
	for _, arg := range args {
		switch arg {
		case "--json":
			jsonOut = true
		case "--":
		case "":
		default:
			if path != "" {
				return fmt.Errorf("project-id takes one path")
			}
			path = arg
		}
	}
	id, err := projectid.Resolve(path)
	if err != nil {
		return err
	}
	if jsonOut {
		return json.NewEncoder(os.Stdout).Encode(id)
	}
	fmt.Fprintln(os.Stdout, id.ID)
	return nil
}
