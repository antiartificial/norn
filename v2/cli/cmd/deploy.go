package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"norn/v2/cli/api"
	"norn/v2/cli/style"
)

func init() {
	rootCmd.AddCommand(deployCmd)
	deployCmd.Flags().StringVar(&deployIdempotencyKey, "idempotency-key", "", "Stable retry key (generated and printed when omitted)")
	deployCmd.Flags().StringVar(&deployImage, "image", "", "Container image reference to deploy (for Fleet/etcd workloads)")
	deployCmd.Flags().StringVar(&deploySpecPath, "spec", "", "Path to repo infraspec.yaml (auto-detected at ./infraspec.yaml when --image is set)")
	deployCmd.Flags().StringVar(&deployCommitSHA, "commit", "", "Git commit SHA (auto-detected from git HEAD when omitted)")
	deployCmd.Flags().StringVar(&deployRegion, "region", "", "Target region override")
	deployCmd.AddCommand(deployStepsCmd)
}

var (
	deployIdempotencyKey string
	deployImage          string
	deploySpecPath       string
	deployCommitSHA      string
	deployRegion         string
)

func resolveDeployInfraSpecYAML(explicitPath string, autoDetect bool) (string, string, error) {
	if strings.TrimSpace(explicitPath) != "" {
		raw, err := os.ReadFile(explicitPath)
		if err != nil {
			return "", "", fmt.Errorf("read --spec %s: %w", explicitPath, err)
		}
		return string(raw), explicitPath, nil
	}
	if autoDetect {
		if raw, err := os.ReadFile("infraspec.yaml"); err == nil {
			return string(raw), "infraspec.yaml", nil
		}
	}
	return "", "", nil
}

func detectGitHeadSHA(explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit)
	}
	out, err := exec.Command("git", "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

var deployCmd = &cobra.Command{
	Use:   "deploy <app> [ref]",
	Short: "Deploy an app from Git or a repo infraspec.yaml + container image",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		appID := args[0]
		ref := "HEAD"
		if len(args) > 1 {
			ref = args[1]
		}

		key, err := requestIdempotencyKey(cmd, deployIdempotencyKey, "norn-deploy")
		if err != nil {
			return err
		}

		useSpecDeploy := strings.TrimSpace(deployImage) != "" || strings.TrimSpace(deploySpecPath) != ""
		var accepted *api.EnqueueResponse
		if useSpecDeploy {
			specYAML, usedPath, err := resolveDeployInfraSpecYAML(deploySpecPath, true)
			if err != nil {
				return err
			}
			image := strings.TrimSpace(deployImage)
			if image == "" {
				image = ref
			}
			commitSHA := detectGitHeadSHA(deployCommitSHA)
			fmt.Println(style.Title.Render("deploying " + appID))
			fmt.Printf("  image: %s\n", image)
			if usedPath != "" {
				fmt.Printf("  spec:  %s\n", usedPath)
			}
			if commitSHA != "" {
				fmt.Printf("  sha:   %s\n", commitSHA)
			}
			fmt.Println()

			accepted, err = client.DeployWithSpec(appID, api.DeployWithSpecRequest{
				Image:         image,
				CommitSHA:     commitSHA,
				Region:        strings.TrimSpace(deployRegion),
				InfraSpecYAML: specYAML,
			}, key)
			if err != nil {
				return fmt.Errorf("deploy failed: %w", err)
			}
		} else {
			fmt.Println(style.Title.Render("deploying " + appID))
			fmt.Printf("  ref: %s\n\n", ref)
			accepted, err = client.Deploy(appID, ref, key)
			if err != nil {
				return fmt.Errorf("deploy failed: %w", err)
			}
		}

		fmt.Printf("  saga: %s\n\n", style.DimText.Render(accepted.SagaID))
		return finishEnqueue(accepted)
	},
}

var deployStepsCmd = &cobra.Command{
	Use:   "steps <deployment-id>",
	Short: "Show recorded deploy or rollback stage checkpoints",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		steps, err := client.DeploymentSteps(args[0])
		if err != nil {
			return err
		}
		fmt.Println(style.Title.Render("deployment steps"))
		if len(steps) == 0 {
			fmt.Println(style.DimText.Render("  no steps recorded"))
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, style.TableHeader.Render("STEP")+"\t"+
			style.TableHeader.Render("STATUS")+"\t"+
			style.TableHeader.Render("ATTEMPT")+"\t"+
			style.TableHeader.Render("STARTED")+"\t"+
			style.TableHeader.Render("MS")+"\t"+
			style.TableHeader.Render("MESSAGE"))
		for _, step := range steps {
			fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%d\t%s\n",
				step.Step,
				step.Status,
				step.Attempt,
				localTime(step.StartedAt),
				step.DurationMs,
				emptyDash(step.Message),
			)
		}
		w.Flush()
		return nil
	},
}
