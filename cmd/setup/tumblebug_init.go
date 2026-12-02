package setup

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/cm-mayfly/cm-mayfly/common"
	"github.com/cm-mayfly/cm-mayfly/internal/openbao"
	"github.com/spf13/cobra"
)

// tumblebugInitCmd represents the tumblebug-init command
var tumblebugInitCmd = &cobra.Command{
	Use:   "tumblebug-init",
	Short: "Initialize CB-Tumblebug with the current running version",
	Long: `Initialize CB-Tumblebug with the current running version.
This command will:
1. Check if CB-Tumblebug is running
2. Check the current running CB-Tumblebug version
3. Download the corresponding version from GitHub
4. Execute the initialization script

Before running this command, you need to create encrypted credential files.
Please refer to: https://github.com/cloud-barista/cb-tumblebug?tab=readme-ov-file#3-initialize-cb-tumblebug-to-configure-multi-cloud-info`,
	Run: func(cmd *cobra.Command, args []string) {
		runTumblebugInit()
	},
}

func init() {
	setupCmd.AddCommand(tumblebugInitCmd)
}

// runTumblebugInit executes the tumblebug initialization process
func runTumblebugInit() {
	fmt.Println("\n[CB-Tumblebug Initialization]")

	// Store current working directory
	originalDir, err := os.Getwd()
	if err != nil {
		fmt.Printf("Error getting current directory: %v\n", err)
		return
	}

	// Check if CB-Tumblebug is running
	if !isTumblebugRunning() {
		fmt.Println("❌ CB-Tumblebug is not running.")
		fmt.Println("Please start the Cloud-Migrator system first:")
		fmt.Println("   ./mayfly infra run")
		fmt.Println()
		fmt.Println("Please try again after the system is running.")
		return
	}

	fmt.Println("✅ CB-Tumblebug is running.")

	// OpenBao must be initialized AND its .env token consistent — multi-init.sh
	// registers credentials against the secret store and silently fails (Phase 1
	// logs flood with "VAULT_TOKEN is not set") when the running cb-tumblebug
	// container holds an empty/invalid token. cb-tumblebug is already running
	// here, so OpenBao is reachable: the shared preflight gives an
	// authoritative verdict and, for recoverable states like a lost/invalid
	// token, tells the user exactly how to restore it — instead of the old
	// dead-end "VAULT_TOKEN missing" error that couldn't tell those apart.
	if pf := openbao.Preflight(false); !pf.OK {
		fmt.Println("❌ OpenBao state is not consistent for tumblebug-init.")
		fmt.Println()
		fmt.Println(pf.Advice)
		return
	}
	fmt.Println("✅ OpenBao VAULT_TOKEN is present and consistent.")
	fmt.Println("Checking Tumblebug execution version...")

	// Get current running CB-Tumblebug version
	version, err := getCurrentTumblebugVersion()
	if err != nil {
		fmt.Printf("Error getting current Tumblebug version: %v\n", err)
		return
	}

	gitTag := "v" + version
	fmt.Printf("✅ Version confirmed: %s\n", version)

	// Check if CB-Tumblebug is healthy
	if !isTumblebugHealthy() {
		fmt.Println("❌ CB-Tumblebug is not healthy yet.")
		fmt.Println("Please wait for CB-Tumblebug to become healthy and try again:")
		fmt.Println("   ./mayfly infra info")
		fmt.Println()
		fmt.Println("Please try again after CB-Tumblebug becomes healthy.")
		return
	}

	fmt.Println("✅ CB-Tumblebug is healthy.")

	// Show warning message about credential files
	showCredentialWarning(gitTag)

	// Ask for user confirmation
	if !askForConfirmation("Do you want to proceed with Tumblebug Init using prepared encrypted credentials?") {
		fmt.Println("Operation cancelled.")
		return
	}

	// Download and initialize Tumblebug
	err = downloadAndInitTumblebug(version, originalDir)
	if err != nil {
		fmt.Printf("Error during Tumblebug initialization: %v\n", err)
		// Return to original directory even on error. The initialization error
		// above is the one worth reporting, so a failure to change back is
		// noted but does not replace it.
		if cderr := os.Chdir(originalDir); cderr != nil {
			fmt.Printf("Warning: Could not return to original directory: %v\n", cderr)
		}
		return
	}

	// Return to original directory
	err = os.Chdir(originalDir)
	if err != nil {
		fmt.Printf("Warning: Could not return to original directory: %v\n", err)
	} else {
		fmt.Printf("\nReturned to original location: %s\n", originalDir)
	}

	fmt.Println("\nCB-Tumblebug initialization completed.")
}

// composePsJSON runs `docker compose ps --format json` for the cloud-migrator
// project and returns its stdout. The project name used to be prefixed onto a
// `/bin/sh -c` string; it is passed through the child environment instead, so
// the compose file path never reaches a shell that could reinterpret it.
func composePsJSON() ([]byte, error) {
	return common.RunCommandOutput(
		"docker",
		[]string{"compose", "-f", common.DefaultDockerComposeConfig, "ps", "--format", "json"},
		[]string{"COMPOSE_PROJECT_NAME=" + common.ComposeProjectName},
	)
}

// isTumblebugRunning checks if CB-Tumblebug container is running
func isTumblebugRunning() bool {
	output, err := composePsJSON()
	if err != nil {
		return false
	}

	// Check if cb-tumblebug service is running
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, "cb-tumblebug") && strings.Contains(line, "running") {
			return true
		}
	}

	return false
}

// isTumblebugHealthy checks if CB-Tumblebug container is healthy
func isTumblebugHealthy() bool {
	output, err := composePsJSON()
	if err != nil {
		return false
	}

	// Check if cb-tumblebug service is healthy
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, "cb-tumblebug") && strings.Contains(line, "healthy") {
			return true
		}
	}

	return false
}

// getExistingTumblebugVersion gets the version of existing cb-tumblebug directory.
//
// It reports the release tag HEAD sits on, or the bare commit hash when HEAD is
// not on a tag — the caller shows either to the user and compares it against the
// wanted tag. The detection itself lives in common.GitCheckoutVersion so that
// this flow and the unattended OpenBao initialization path read a checkout the
// same way (notably the --tags rule, which cb-tumblebug's lightweight release
// tags depend on).
func getExistingTumblebugVersion(cbTumblebugDir string) (string, error) {
	tag, commit, err := common.GitCheckoutVersion(cbTumblebugDir)
	if err != nil {
		return "", err
	}
	if tag == "" {
		return commit, nil
	}
	return tag, nil
}

// showCredentialWarning displays warning about credential files and prerequisites
func showCredentialWarning(gitTag string) {
	cloneCmd := fmt.Sprintf("git clone -b %s https://github.com/cloud-barista/cb-tumblebug.git", gitTag)
	fmt.Printf("\n[ Important Notice ]\n")
	fmt.Printf("Tumblebug %s version is running.\n", gitTag)
	fmt.Println("Encrypted credential files must be prepared before running Tumblebug initialization.")
	fmt.Println("If encrypted credential files are not available, please create them first by referring to the guide below.")
	fmt.Printf("   Guide: https://github.com/cloud-barista/cb-tumblebug/tree/%s?tab=readme-ov-file#3-initialize-cb-tumblebug-to-configure-multi-cloud-info\n", gitTag)
	fmt.Printf("   Download: %s\n", cloneCmd)

	fmt.Println()
	fmt.Println("Additionally, CB-Tumblebug initialization requires the following prerequisites:")
	fmt.Println("  • uv package manager (for Python dependency management)")
	fmt.Println("  • Other system dependencies as needed by the specific version")
	fmt.Println()
	fmt.Println("If any prerequisites are missing, you will receive appropriate error messages")
	fmt.Println("with installation guidance during the initialization process.")
	fmt.Println()
}

// readLine reads one line from r byte-by-byte, returning the line content
// without the trailing newline.
//
// Why not bufio.Reader.ReadString('\n')? bufio pre-fetches up to its buffer
// size (4096 bytes by default) into a process-local buffer on each Read call.
// When this command hands stdin off to a child shell (multi-init.sh, init.py),
// the child only sees what's still unread on the fd — anything bufio already
// pulled into our memory is invisible to the child. Under piped input like
//
//	printf "y\n2\ndefault\n" | mayfly setup tumblebug-init
//
// that means multi-init.sh's `read -s -p` would block waiting for a password
// we've already "consumed" into our buffer. Reading exactly one byte per
// kernel call keeps the unread bytes on the fd where the child can see them.
func readLine(r io.Reader) (string, error) {
	var sb strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if buf[0] == '\n' {
				return sb.String(), nil
			}
			sb.WriteByte(buf[0])
		}
		if err != nil {
			return sb.String(), err
		}
	}
}

// askForConfirmation asks user for confirmation
func askForConfirmation(message string) bool {
	for {
		fmt.Printf("%s (y/N): ", message)
		response, err := readLine(os.Stdin)
		if err != nil {
			fmt.Printf("Error reading input: %v\n", err)
			return false
		}

		response = strings.TrimSpace(strings.ToLower(response))
		if response == "y" || response == "yes" {
			return true
		} else if response == "n" || response == "no" || response == "" {
			return false
		}
		fmt.Println("Please enter 'y' for yes or 'n' for no.")
	}
}

// getCurrentTumblebugVersion gets the current running CB-Tumblebug version
func getCurrentTumblebugVersion() (string, error) {
	// First try to get version from docker compose ps
	version, err := getVersionFromDockerCompose()
	if err == nil && version != "" {
		return version, nil
	}

	// Fallback to docker-compose.yaml file
	version, err = getVersionFromDockerComposeFile()
	if err != nil {
		return "", fmt.Errorf("could not determine Tumblebug version: %v", err)
	}

	return version, nil
}

// getVersionFromDockerCompose gets version from running docker compose ps
func getVersionFromDockerCompose() (string, error) {
	output, err := composePsJSON()
	if err != nil {
		return "", err
	}

	// Parse JSON output to find cb-tumblebug service
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if strings.Contains(line, "cb-tumblebug") && strings.Contains(line, "cloudbaristaorg/cb-tumblebug:") {
			// Extract version from image name
			re := regexp.MustCompile(`cloudbaristaorg/cb-tumblebug:([0-9]+\.[0-9]+\.[0-9]+)`)
			matches := re.FindStringSubmatch(line)
			if len(matches) > 1 {
				return matches[1], nil
			}
		}
	}

	return "", fmt.Errorf("version not found in docker compose ps output")
}

// getVersionFromDockerComposeFile gets version from docker-compose.yaml file
func getVersionFromDockerComposeFile() (string, error) {
	file, err := os.Open(common.DefaultDockerComposeConfig)
	if err != nil {
		return "", err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "image: cloudbaristaorg/cb-tumblebug:") {
			// Extract version from image line
			re := regexp.MustCompile(`cloudbaristaorg/cb-tumblebug:([0-9]+\.[0-9]+\.[0-9]+)`)
			matches := re.FindStringSubmatch(line)
			if len(matches) > 1 {
				return matches[1], nil
			}
		}
	}

	return "", fmt.Errorf("version not found in docker-compose.yaml")
}

// downloadAndInitTumblebug downloads and initializes Tumblebug
func downloadAndInitTumblebug(version, originalDir string) error {
	// Convert version to GitHub tag format (add 'v' prefix)
	gitTag := "v" + version

	// Create target directory. Both paths are built from $HOME plus fixed
	// segments — no flag or argument contributes to them — and Clean resolves
	// the result before it reaches any file operation.
	targetDir := filepath.Clean(filepath.Join(os.Getenv("HOME"), "go", "src", "github.com", "cloud-barista"))
	cbTumblebugDir := filepath.Clean(filepath.Join(targetDir, "cb-tumblebug"))

	fmt.Printf("Downloading CB-Tumblebug %s version from GitHub...\n", gitTag)
	fmt.Printf("Target directory: %s\n", cbTumblebugDir)

	// Check if directory already exists
	if _, err := os.Stat(cbTumblebugDir); err == nil { // #nosec G703 -- $HOME plus fixed segments, cleaned above
		return handleExistingDirectory(cbTumblebugDir, gitTag, targetDir, originalDir)
	}

	// Create directory structure. 0750 rather than 0755: only the operator who
	// runs mayfly reads this checkout.
	err := os.MkdirAll(targetDir, 0750) // #nosec G703 -- $HOME plus fixed segments, cleaned above
	if err != nil {
		return fmt.Errorf("failed to create target directory: %v", err)
	}

	// Change to target directory
	err = os.Chdir(targetDir)
	if err != nil {
		return fmt.Errorf("failed to change to target directory: %v", err)
	}

	// Clone the repository with specific tag
	cloneArgs := []string{"clone", "-b", gitTag, "https://github.com/cloud-barista/cb-tumblebug.git"}
	fmt.Printf("Executing command: git %s\n", strings.Join(cloneArgs, " "))

	err = common.RunCommand("git", cloneArgs, nil)
	if err != nil {
		return fmt.Errorf("failed to clone repository: %v", err)
	}

	// Initialize Tumblebug
	fmt.Printf("\nExecuting cb-tumblebug in %s folder...\n", cbTumblebugDir)
	return initializeTumblebug(cbTumblebugDir, originalDir)
}

// handleExistingDirectory handles the case when cb-tumblebug directory already exists
func handleExistingDirectory(cbTumblebugDir, gitTag, targetDir, originalDir string) error {
	// Check the version of existing directory
	existingVersion, err := getExistingTumblebugVersion(cbTumblebugDir)
	if err != nil {
		// If we can't determine the version, treat it as different version
		fmt.Printf("Existing Tumblebug directory found in %s folder, but unable to determine version.\n", cbTumblebugDir)
		fmt.Printf("Current running version: %s\n", gitTag)
		return showMenuAndHandleChoice(cbTumblebugDir, gitTag, targetDir, originalDir, "unknown", true)
	}

	// Check if the existing version is exactly the same as the running version
	if existingVersion == gitTag {
		// Same version and on the correct tag: nothing to decide. The source is
		// already what this run needs, so asking the user to choose between
		// "download fresh" and "use existing" only adds a prompt to the normal
		// path. `infra run` clones the same tag on demand during OpenBao
		// initialization, so a matching checkout is the common case rather than
		// the exception.
		fmt.Printf("Same version of Tumblebug (%s) is already checked out in %s folder. Using it.\n", gitTag, cbTumblebugDir)
		fmt.Printf("\nExecuting cb-tumblebug in %s folder...\n", cbTumblebugDir)
		return initializeTumblebug(cbTumblebugDir, originalDir)
	} else {
		// Different version or not on the correct tag
		fmt.Printf("Different version of Tumblebug found in %s folder.\n", cbTumblebugDir)
		fmt.Printf("Current running version: %s\n", gitTag)
		fmt.Printf("Existing directory version: %s\n", existingVersion)

		// Check if the tag exists in the repository but is not checked out
		if isTagExistsInRepo(cbTumblebugDir, gitTag) {
			fmt.Printf("The running version (%s) exists in the repository but is not currently checked out.\n", gitTag)
			fmt.Printf("Please use 'cd %s && git checkout %s' to switch to the correct version.\n", cbTumblebugDir, gitTag)
			fmt.Printf("Alternatively, you can select one of the options below to switch to the current tag version.")
		}

		return showMenuAndHandleChoice(cbTumblebugDir, gitTag, targetDir, originalDir, existingVersion, true)
	}
}

// isTagExistsInRepo checks if a specific tag exists in the repository
func isTagExistsInRepo(cbTumblebugDir, gitTag string) bool {
	return common.GitTagExists(cbTumblebugDir, gitTag)
}

// showMenuAndHandleChoice shows menu and handles user choice
func showMenuAndHandleChoice(cbTumblebugDir, gitTag, targetDir, originalDir, existingVersion string, isDifferentVersion bool) error {
	for {
		if isDifferentVersion {
			fmt.Println("\nPlease select an option:")
			fmt.Println("1. Delete and download fresh")
			fmt.Println("2. Switch to current version and continue initialization")
			fmt.Println("3. Switch to current version and exit")
			fmt.Println("0. Exit")
			fmt.Print("Enter your choice (0-3): ")
		} else {
			fmt.Println("\nPlease select an option:")
			fmt.Println("1. Delete and download fresh")
			fmt.Println("2. Use existing files")
			fmt.Println("0. Exit")
			fmt.Print("Enter your choice (0-2): ")
		}

		response, err := readLine(os.Stdin)
		if err != nil {
			return fmt.Errorf("error reading input: %v", err)
		}

		choice := strings.TrimSpace(response)
		switch choice {
		case "1":
			return removeAndDownloadFresh(cbTumblebugDir, gitTag, targetDir, originalDir)
		case "2":
			if isDifferentVersion {
				// Switch to the correct version and execute
				err := switchToVersion(cbTumblebugDir, gitTag)
				if err != nil {
					fmt.Printf("Error switching to version %s: %v\n", gitTag, err)
					return err
				}
				fmt.Printf("\nExecuting cb-tumblebug in %s folder...\n", cbTumblebugDir)
				return initializeTumblebug(cbTumblebugDir, originalDir)
			} else {
				// Use existing files
				fmt.Printf("\nExecuting cb-tumblebug in %s folder...\n", cbTumblebugDir)
				return initializeTumblebug(cbTumblebugDir, originalDir)
			}
		case "3":
			if isDifferentVersion {
				// Switch to the correct version and exit
				err := switchToVersion(cbTumblebugDir, gitTag)
				if err != nil {
					fmt.Printf("Error switching to version %s: %v\n", gitTag, err)
					return err
				}
				fmt.Printf("Successfully switched to version %s. You can now run the initialization manually.\n", gitTag)
				return nil
			} else {
				fmt.Println("Invalid choice. Please enter 0, 1, or 2.")
			}
		case "0":
			fmt.Println("Operation cancelled.")
			return fmt.Errorf("operation cancelled by user")
		default:
			if isDifferentVersion {
				fmt.Println("Invalid choice. Please enter 0, 1, 2, or 3.")
			} else {
				fmt.Println("Invalid choice. Please enter 0, 1, or 2.")
			}
		}
	}
}

// switchToVersion switches the repository to the specified version
func switchToVersion(cbTumblebugDir, gitTag string) error {
	fmt.Printf("Switching to version %s...\n", gitTag)

	// The directory was cloned for an earlier lineup, so the tag the running
	// cb-tumblebug uses is usually not present locally yet.
	if !common.GitTagExists(cbTumblebugDir, gitTag) {
		fmt.Printf("Tag %s is not in the local checkout. Fetching it from origin...\n", gitTag)
		if err := common.GitFetchTag(cbTumblebugDir, gitTag); err != nil {
			return fmt.Errorf("failed to fetch version %s: %w", gitTag, err)
		}
	}

	output, err := common.GitOutputInDir(cbTumblebugDir, "checkout", gitTag)
	if err != nil {
		return fmt.Errorf("failed to checkout version %s: %w", gitTag, err)
	}

	fmt.Printf("Successfully switched to version %s\n", gitTag)
	fmt.Printf("Output: %s\n", string(output))
	return nil
}

// assertUnderCheckoutRoot reports whether target sits strictly inside root.
// The recursive delete below is the one irreversible step in this file, so the
// path it is handed is checked against the directory it is supposed to live in
// rather than trusted because of how it was built.
func assertUnderCheckoutRoot(root, target string) error {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("failed to resolve the checkout directory %s: %w", root, err)
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return fmt.Errorf("failed to resolve the removal target %s: %w", target, err)
	}
	rel, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return fmt.Errorf("failed to compare %s against %s: %w", absTarget, absRoot, err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to remove %s: it lies outside %s", absTarget, absRoot)
	}
	return nil
}

// removeAndDownloadFresh removes existing directory and downloads fresh copy
func removeAndDownloadFresh(cbTumblebugDir, gitTag, targetDir, originalDir string) error {
	// Remove existing directory
	if err := assertUnderCheckoutRoot(targetDir, cbTumblebugDir); err != nil {
		return err
	}
	err := os.RemoveAll(cbTumblebugDir) // #nosec G703 -- checked to be inside targetDir just above
	if err != nil {
		return fmt.Errorf("failed to remove existing directory: %v", err)
	}

	// Change to target directory
	err = os.Chdir(targetDir)
	if err != nil {
		return fmt.Errorf("failed to change to target directory: %v", err)
	}

	// Clone fresh copy
	cloneArgs := []string{"clone", "-b", gitTag, "https://github.com/cloud-barista/cb-tumblebug.git"}
	fmt.Printf("Executing command: git %s\n", strings.Join(cloneArgs, " "))

	err = common.RunCommand("git", cloneArgs, nil)
	if err != nil {
		return fmt.Errorf("failed to clone repository: %v", err)
	}

	fmt.Printf("\nExecuting cb-tumblebug in %s folder...\n", cbTumblebugDir)
	return initializeTumblebug(cbTumblebugDir, originalDir)
}

// tumblebugInitEnv builds the environment handed to the initialization script.
//
// cb-tumblebug's init.py authenticates to the running server with Basic Auth
// taken from TB_API_USERNAME / TB_API_PASSWORD, and falls back to "default"
// when neither is set. mayfly starts that server with whatever conf/docker/.env
// declares, so on a deployment that changed those values the init run
// authenticated as "default" and stopped on a 401. The message it prints then
// points at the wrong thing entirely - "OpenBao credential store is NOT
// available ... Fix: start OpenBao and services" - because the status endpoint
// it happened to call first is an OpenBao one. The reader goes looking at the
// vault, which is healthy.
//
// The .env is the file that started the server, so it is the one source that
// cannot disagree with it. A value already exported in the environment still
// wins: an operator setting TB_API_USERNAME by hand is stating an intent that a
// file should not override.
func tumblebugInitEnv(parent []string, dotEnv map[string]string) []string {
	env := append([]string(nil), parent...)
	for _, name := range []string{"TB_API_USERNAME", "TB_API_PASSWORD"} {
		if envDefined(parent, name) {
			continue
		}
		if v := dotEnv[name]; v != "" {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// envDefined reports whether name is present in an os.Environ()-shaped slice.
func envDefined(env []string, name string) bool {
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}

// initializeTumblebug initializes Tumblebug by running setup.env and init.sh
func initializeTumblebug(cbTumblebugDir, originalDir string) error {
	fmt.Printf("Starting CB-Tumblebug initialization: %s\n", cbTumblebugDir)

	// Phase 0 (OpenBao init + container restart + init.json verify) is now
	// owned by internal/openbao.Init() and triggered explicitly via
	// `setup openbao init` or implicitly by `infra run` before any other
	// service is brought up. By the time we reach here:
	//   - VAULT_TOKEN is in .env  (runTumblebugInit guards this)
	//   - cb-tumblebug is healthy and started with that token in its env
	// So this script only runs Phase 1: multi-init.sh (or init.sh on
	// legacy 0.12.8 and below) to register credentials and fetch the
	// multi-CSP catalog.
	//
	// Since cb-tumblebug 0.12.25 the server registers credentials to OpenBao
	// itself (multi-init.sh's Step 1 host script is gone), so it reads the
	// token from its own container env rather than from mayfly's .env. There
	// is nothing here that consumes ENV_FILE anymore — openbao-init.sh still
	// takes it, but internal/openbao.Init() passes it directly.
	// The script carries no interpolated paths. It used to start with
	// `cd "<cbTumblebugDir>"`, and that path is built from $HOME — a shell
	// re-parses whatever it holds, and double quotes stop word splitting but not
	// command substitution. The directory is now set on the child process
	// instead (cmd.Dir below), so nothing outside this literal reaches the
	// shell.
	script := `#!/bin/bash
set -e

echo "Current location: $(pwd)"

# Resolve the encryption password. cb-tumblebug's init.py honours an explicit
# --key-file argument first, then ~/.cloud-barista/.tmp_enc_key, then the
# MULTI_INIT_PWD environment variable, and finally falls back to an interactive
# prompt. multi-init.sh wraps init.py but starts with its own non-skippable
# read for MULTI_INIT_PWD, so we always have to feed it something on stdin.
# The token doesn't actually matter — .tmp_enc_key wins downstream — but the
# read has to be satisfied. Use the project-standard "default".
KEYFILE="$HOME/.cloud-barista/.tmp_enc_key"
PWD_CHANNEL="prompt"
if [ -f "$KEYFILE" ]; then
    PWD_CHANNEL="keyfile"
elif [ -n "$MULTI_INIT_PWD" ]; then
    PWD_CHANNEL="env"
fi
echo "tumblebug-init password channel: ${PWD_CHANNEL}"
# Fetch method choice presented inside init.py:
#   a/a+ : restore from bundled assets (no live CSP fetch)
#   b    : fresh fetch from CSPs (excluding Azure) — what cm-mayfly defaults to
#   c    : fresh fetch including Azure (~40+ minutes)
TB_INIT_PWD_INPUT="${MULTI_INIT_PWD:-default}"
TB_INIT_FETCH_METHOD="${TB_INIT_FETCH_METHOD:-b}"

# cb-tumblebug 0.12.9+ uses multi-init.sh (OpenBao + Tumblebug unified init)
# cb-tumblebug 0.12.8 and below uses init.sh (legacy fallback)
if [ -f "init/multi-init.sh" ]; then
    echo "Detected init/multi-init.sh - using unified init (OpenBao + Tumblebug)"
    chmod +x init/multi-init.sh
    # Run interactively: the script's prompts (password read, init.py fetch-method
    # choice, confirmations) are exposed to the user, who answers them directly.
    # We deliberately do NOT pre-feed fixed values — the prompt sequence is owned
    # by cb-tumblebug and changes by version/condition, so any hardcoded answer
    # (e.g. a fixed "y") misaligns and causes wrong answers / hang / "Invalid
    # input" loops. (MULTI_INIT_PWD/.tmp_enc_key are honoured downstream by
    # init.py for the actual decryption regardless of this prompt.)
    ./init/multi-init.sh
    echo "multi-init.sh execution completed"
elif [ -f "init/init.sh" ]; then
    echo "Detected init/init.sh (legacy) - using Tumblebug-only init"
    chmod +x init/init.sh
    ./init/init.sh
    echo "init.sh execution completed"
else
    echo "Error: neither init/multi-init.sh nor init/init.sh found."
    exit 1
fi

echo "CB-Tumblebug initialization completed."
`

	// Write the script to a temporary file.
	//
	// The name used to be a fixed /tmp/tumblebug_init.sh. /tmp is world-writable,
	// os.WriteFile follows a symlink it finds at that path, and the file is
	// executed moments after being written — so any other local user could have
	// pre-created the name or swapped the contents in between. os.CreateTemp
	// picks a name nobody can predict and creates it exclusively; 0700 keeps the
	// script readable and runnable by its owner only.
	tmpFile, err := os.CreateTemp("", "tumblebug_init-*.sh")
	if err != nil {
		return fmt.Errorf("failed to create temporary script: %v", err)
	}
	tmpScript := tmpFile.Name()
	defer os.Remove(tmpScript)
	if _, err := tmpFile.Write([]byte(script)); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("failed to write temporary script: %v", err)
	}
	if err := tmpFile.Chmod(0700); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("failed to set permissions on temporary script: %v", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("failed to close temporary script: %v", err)
	}

	// Execute the script in a new shell with proper stdin/stdout/stderr handling
	fmt.Println("Executing Tumblebug initialization in separate shell...")
	fmt.Println("Note: You will be prompted for user input during the initialization process.")

	cmd := exec.Command("/bin/bash", tmpScript) // #nosec G204 -- tmpScript is a temporary file this function just created
	cmd.Dir = cbTumblebugDir
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin // This ensures stdin is properly connected

	dotEnv, err := common.ParseDotEnv(common.DefaultDotEnvPath())
	if err != nil {
		// Not fatal on its own: the file is only needed when it changed the
		// credentials away from cb-tumblebug's own defaults, and if it did, the
		// 401 that follows says so.
		fmt.Printf("Warning: could not read %s (%v) - the initialization will authenticate with cb-tumblebug's default credentials.\n",
			common.DefaultDotEnvPath(), err)
		dotEnv = nil
	}
	cmd.Env = tumblebugInitEnv(os.Environ(), dotEnv)

	err = cmd.Run()
	if err != nil {
		return fmt.Errorf("failed to execute initialization script: %v", err)
	}

	return nil
}
