package main

import (
	"fmt"
	"strings"
)

// Validate options at the command boundary so ignored flags cannot change scope.
func validateCommandOptions(words []string, o options) error {
	if len(words) == 0 {
		return nil
	}
	command := words[0]
	if command == "task" || command == "spec" {
		return nil
	} // These handlers validate operation-specific options.
	allowed := map[string]string{
		"status":  " store tui watch format state interval settings config ",
		"log":     " store task role session tail follow verbose format ",
		"doctor":  " store config format ",
		"work":    " config context ",
		"rpc":     " store ",
		"version": " ",
	}
	switch command {
	case "store":
		if len(words) < 2 {
			return nil
		}
		switch words[1] {
		case "configure":
			allowed[command] = " store file operation-id expected-revision expected-commit reason "
		case "init":
			allowed[command] = " store product "
		case "inspect", "validate":
			allowed[command] = " store "
		case "register":
			allowed[command] = " "
		}
	case "resource":
		if len(words) == 2 && words[1] == "list" {
			allowed[command] = " store "
		} else if len(words) >= 3 {
			switch words[2] {
			case "inspect":
				allowed[command] = " store "
			case "status":
				allowed[command] = " store config "
			case "create":
				allowed[command] = " store file operation-id expected-revision expected-commit reason "
			case "update":
				allowed[command] = " store config file operation-id expected-revision expected-commit reason "
			case "delete":
				allowed[command] = " store config operation-id expected-revision expected-commit reason "
			case "acquire", "release":
				allowed[command] = " store config operation-id task expected-claim reason "
			}
		}
	case "daemon":
		if len(words) < 2 {
			return nil
		}
		switch words[1] {
		case "start", "status":
			allowed[command] = " config "
		case "stop", "restart":
			allowed[command] = " config now "
		case "log":
			allowed[command] = " config follow task session role tail verbose format "
		case "serve":
			allowed[command] = " config session "
		}
	case "worktree":
		if len(words) < 2 {
			return nil
		}
		switch words[1] {
		case "list":
			allowed[command] = " source "
		case "create":
			allowed[command] = " source output branch base "
		case "diff":
			allowed[command] = " source base format "
		case "remove":
			allowed[command] = " source output "
		}
	}
	if permitted, ok := allowed[command]; ok {
		for key := range o {
			if !strings.Contains(permitted, " "+key+" ") {
				return fmt.Errorf("%s does not accept --%s", strings.Join(words, " "), key)
			}
		}
	}
	if (o.get("expected-revision") == "") != (o.get("expected-commit") == "") {
		return fmt.Errorf("expected-revision and expected-commit must be supplied together")
	}
	return nil
}
