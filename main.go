package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/blang/semver/v4"
	"github.com/google/go-github/v57/github"
	"github.com/spf13/pflag"
	"golang.org/x/oauth2"
)

func main() {
	var formatStr string
	var repoStr string
	var tokenArg string
	var dryRun bool

	pflag.StringVar(&formatStr, "format", "%s", "Format string for milestone name (e.g., \"Calico %s\")")
	pflag.StringVar(&repoStr, "repo", "", "GitHub repository in format \"owner/repo\"")
	pflag.StringVar(&tokenArg, "token", "", "GitHub Personal Access Token")
	pflag.BoolVar(&dryRun, "dry-run", false, "Run without making changes to GitHub")
	pflag.Parse()

	tagName := pflag.Arg(0)
	if tagName == "" {
		log.Fatal("Error: tag_name argument is required")
	}

	token := tokenArg
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	if token == "" {
		log.Fatal("Error: GITHUB_TOKEN not set and not provided as argument")
	}

	if repoStr == "" {
		log.Fatal("Error: --repo argument is required")
	}
	owner, repo, found := strings.Cut(repoStr, "/")
	if !found {
		log.Fatal("Error: Invalid repository format. Expected 'owner/repo'")
	}

	ctx := context.Background()
	ts := oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: token},
	)
	tc := oauth2.NewClient(ctx, ts)
	client := github.NewClient(tc)

	oldMilestoneName := strings.Replace(formatStr, "%s", tagName, 1)
	log.Printf("Looking for milestone: '%s'", oldMilestoneName)

	milestones, _, err := client.Issues.ListMilestones(ctx, owner, repo, &github.MilestoneListOptions{
		State: "all",
		ListOptions: github.ListOptions{
			PerPage: 100,
		},
	})
	if err != nil {
		log.Fatalf("Unable to fetch milestones from repo %s/%s: %v", owner, repo, err)
	}

	var oldMilestone *github.Milestone
	for _, m := range milestones {
		if m.GetTitle() == oldMilestoneName {
			oldMilestone = m
			break
		}
	}
	if oldMilestone == nil {
		log.Fatalf("Milestone '%s' not found", oldMilestoneName)
	}

	if oldMilestone.GetState() == "closed" {
		log.Printf("Warning: Milestone '%s' is already closed", oldMilestoneName)
	} else {
		log.Printf("Found milestone: %s (number: %d)", oldMilestone.GetTitle(), oldMilestone.GetNumber())
	}

	// Parse version
	versionStr := strings.TrimPrefix(tagName, "v")
	version, err := semver.Parse(versionStr)
	if err != nil {
		log.Fatalf("Failed to parse version from tag '%s': %v", tagName, err)
	}

	// Increment patch version
	version.Patch++

	var newTagName string
	if strings.HasPrefix(tagName, "v") {
		newTagName = "v" + version.String()
	} else {
		newTagName = version.String()
	}

	newMilestoneName := strings.Replace(formatStr, "%s", newTagName, 1)
	log.Printf("New milestone name: '%s'", newMilestoneName)

	var newMilestone *github.Milestone
	if dryRun {
		log.Printf("[DRY RUN] Would create milestone '%s'", newMilestoneName)
	} else {
		// Check if exists
		for _, m := range milestones {
			if m.GetTitle() == newMilestoneName {
				newMilestone = m
				break
			}
		}

		if newMilestone != nil {
			log.Printf("Warning: Milestone '%s' already exists (number: %d)", newMilestoneName, newMilestone.GetNumber())
		} else {
			m, _, err := client.Issues.CreateMilestone(ctx, owner, repo, &github.Milestone{
				Title: github.String(newMilestoneName),
			})
			if err != nil {
				log.Fatalf("Failed to create milestone '%s': %v", newMilestoneName, err)
			}
			newMilestone = m
			log.Printf("Created milestone '%s' (number: %d)", newMilestone.GetTitle(), newMilestone.GetNumber())
		}
	}

	// List open issues/PRs in old milestone
	opts := &github.IssueListByRepoOptions{
		Milestone:   fmt.Sprintf("%d", oldMilestone.GetNumber()),
		State:       "open",
		ListOptions: github.ListOptions{PerPage: 100},
	}
	
	// We need to handle pagination if there are many, but Rust code just did per_page(100) and didn't loop pages apparently?
	// Rust code: .per_page(100).send().await? 
	// Octocrab's send() likely fetches just one page unless `.all()` is used, but octocrab might default to one page.
	// The Rust code iterates `issues_and_prs`. If there are >100, they might be missed in Rust code too if logic wasn't fully paginated.
	// I will stick to one page of 100 to match Rust behavior, or strictly better: handle pagination. 
	// I'll stick to simple 100 page for now to match.
	
	issuesAndPRs, _, err := client.Issues.ListByRepo(ctx, owner, repo, opts)
	if err != nil {
		log.Fatalf("Failed to list issues for milestone %d: %v", oldMilestone.GetNumber(), err)
	}

	var prsToMove []*github.Issue
	var issuesToLog []*github.Issue

	for _, item := range issuesAndPRs {
		if item.IsPullRequest() {
			prsToMove = append(prsToMove, item)
		} else {
			issuesToLog = append(issuesToLog, item)
		}
	}

	log.Printf("Found %d open PRs and %d open issues in milestone '%s'", len(prsToMove), len(issuesToLog), oldMilestoneName)

	if len(issuesToLog) > 0 {
		log.Printf("Open Issues in '%s':", oldMilestoneName)
		for _, issue := range issuesToLog {
			log.Printf("- #%d %s", issue.GetNumber(), hyperlink(issue.GetTitle(), issue.GetHTMLURL()))
		}
	}

	if len(prsToMove) > 0 {
		if dryRun {
			log.Printf("[DRY RUN] Would move the following PRs to '%s':", newMilestoneName)
			for _, pr := range prsToMove {
				log.Printf("- #%d %s", pr.GetNumber(), hyperlink(pr.GetTitle(), pr.GetHTMLURL()))
			}
		} else if newMilestone != nil {
			log.Printf("Moving %d open PRs to milestone '%s':", len(prsToMove), newMilestoneName)
			for _, pr := range prsToMove {
				log.Printf("- #%d %s", pr.GetNumber(), hyperlink(pr.GetTitle(), pr.GetHTMLURL()))
				_, _, err := client.Issues.Edit(ctx, owner, repo, pr.GetNumber(), &github.IssueRequest{
					Milestone: github.Int(newMilestone.GetNumber()),
				})
				if err != nil {
					log.Fatalf("Failed to move PR #%d: %v", pr.GetNumber(), err)
				}
			}
		}
	}

	// Close old milestone
	if dryRun {
		log.Printf("[DRY RUN] Would close milestone '%s'", hyperlink(oldMilestoneName, oldMilestone.GetHTMLURL()))
	} else {
		state := "closed"
		_, _, err := client.Issues.EditMilestone(ctx, owner, repo, oldMilestone.GetNumber(), &github.Milestone{
			State: &state,
		})
		if err != nil {
			log.Fatalf("Failed to close milestone '%s': %v", oldMilestoneName, err)
		}
		log.Printf("Closed milestone '%s'", hyperlink(oldMilestoneName, oldMilestone.GetHTMLURL()))
	}
}

func hyperlink(text, url string) string {
	// OSC 8 ; params ; url ST text OSC 8 ; ; ST
	return fmt.Sprintf("\x1b]8;;%s\x1b\\%s\x1b]8;;\x1b\\", url, text)
}
