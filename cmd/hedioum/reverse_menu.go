package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/AlecAivazis/survey/v2"
	"github.com/fatih/color"
	"github.com/hedioum/Hedioum-Pool-Tunnel/config"
)

func editReverseListenerMenu(cfg *config.AppConfig, node config.ForeignNode) {
	const configure = "Configure the reverse listener"
	const disable = "Disable reverse and restore forward dialing"
	options := []string{configure, "Back"}
	if node.ReverseListener != nil {
		options = []string{configure, disable, "Back"}
	}
	var action string
	if err := survey.AskOne(&survey.Select{Message: "Reverse tunnel (hub side)", Options: options}, &action); err != nil || action == "Back" {
		return
	}
	args := []string{"reverse-iran", "--alias", node.Alias}
	if action == disable {
		runReverseMenuCommand(cfg, "", append(args, "--off"))
		return
	}
	values := struct {
		Bind, Allow, Advertise, Pipes, MaxPipes string
		ProxyProtocol                           bool
	}{}
	defaults := config.ReverseListener{}
	if node.ReverseListener != nil {
		defaults = *node.ReverseListener
	}
	err := survey.Ask([]*survey.Question{
		{Name: "Bind", Prompt: &survey.Input{Message: "Listener IP:port", Default: defaults.Bind}, Validate: survey.Required},
		{Name: "Allow", Prompt: &survey.Input{Message: "Allowed foreign source CIDR", Default: defaults.Allow}, Validate: survey.Required},
		{Name: "Advertise", Prompt: &survey.Input{Message: "Public hub host:port advertised to the foreign", Default: defaults.Advertise}, Validate: survey.Required},
		{Name: "Pipes", Prompt: &survey.Input{Message: "Baseline number of pipes", Default: strconv.Itoa(max(defaults.Pipes, 3))}, Validate: survey.Required},
		{Name: "MaxPipes", Prompt: &survey.Input{Message: "Maximum pipes (0 for fixed count)", Default: strconv.Itoa(defaults.MaxPipes)}, Validate: survey.Required},
		{Name: "ProxyProtocol", Prompt: &survey.Confirm{Message: "Require a PROXY header from the loopback front proxy?", Default: defaults.ProxyProtocol}},
	}, &values)
	if err != nil {
		return
	}
	args = append(args, "--listen", strings.TrimSpace(values.Bind), "--allow", strings.TrimSpace(values.Allow),
		"--advertise", strings.TrimSpace(values.Advertise), "--pipes", strings.TrimSpace(values.Pipes),
		"--max-pipes", strings.TrimSpace(values.MaxPipes), "--proxy-protocol="+strconv.FormatBool(values.ProxyProtocol))
	runReverseMenuCommand(cfg, "", args)
}

func runHubReverseMenu(cfg *config.AppConfig) {
	const configure = "Configure a reverse node"
	const toggle = "Change shared listener authentication"
	var action string
	if err := survey.AskOne(&survey.Select{Message: "Advanced settings (hub side)", Options: []string{configure, toggle, "Back"}}, &action); err != nil {
		return
	}
	switch action {
	case configure:
		if node, ok := pickNode(cfg, "Select a node for reverse settings"); ok {
			editReverseListenerMenu(cfg, node)
		}
	case toggle:
		on := cfg.SharedReverseAuth
		if err := survey.AskOne(&survey.Confirm{Message: "Allow distinct reverse credentials on one listener?", Default: on}, &on); err != nil {
			return
		}
		flag := "--off"
		if on {
			flag = "--on"
		}
		runReverseMenuCommand(cfg, "", []string{"reverse-shared-auth", flag})
	}
}

func runForeignReverseMenu(cfg *config.AppConfig) {
	const configure = "Import pairing for a hub"
	const disable = "Stop reverse dialing to a hub"
	var action, name string
	if err := survey.AskOne(&survey.Select{Message: "Reverse tunnel (foreign side)", Options: []string{configure, disable, "Back"}}, &action); err != nil || action == "Back" {
		return
	}
	if err := survey.AskOne(&survey.Input{Message: "Hub name", Default: "default"}, &name, survey.WithValidator(survey.Required)); err != nil {
		return
	}
	args := []string{"reverse-foreign", "--hub", strings.TrimSpace(name)}
	if action == disable {
		runReverseMenuCommand(cfg, "", append(args, "--off"))
		return
	}
	var pairing string
	var dialOnly bool
	if err := survey.AskOne(&survey.Password{Message: "Paste the complete reverse pairing JSON"}, &pairing, survey.WithValidator(survey.Required)); err != nil {
		return
	}
	if err := survey.AskOne(&survey.Confirm{Message: "Dial out only (disable foreign listeners and its HTTP decoy)?"}, &dialOnly); err != nil {
		return
	}
	runReverseMenuCommand(cfg, pairing, append(args, "--dial-out-only="+strconv.FormatBool(dialOnly)))
}

// Use the same command validation and persistence from the menu. Pairing
// credentials are supplied on stdin, where they never enter the argument list.
func runReverseMenuCommand(cfg *config.AppConfig, input string, args []string) {
	executable, err := os.Executable()
	if err != nil {
		color.Red("[x] %v", err)
		return
	}
	cmd := exec.Command(executable, args...)
	cmd.Stdin = strings.NewReader(input)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		color.Red("[x] Reverse settings were not applied: %v", err)
		return
	}
	saved, err := config.LoadConfig()
	if err != nil {
		color.Red("[x] %v", err)
		return
	}
	*cfg = *saved
	fmt.Println("Use Restart the Service to activate the saved reverse settings.")
}
