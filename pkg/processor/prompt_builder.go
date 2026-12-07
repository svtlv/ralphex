package processor

import (
	"strings"

	"github.com/svtlv/ralphex/pkg/config"
	"github.com/svtlv/ralphex/pkg/status"
)

type promptBuilder struct {
	cfg                    Config
	log                    Logger
	locator                *planLocator
	codexFrontmatterWarned map[string]bool
}

type promptBuilderOpts struct {
	cfg     Config
	log     Logger
	locator *planLocator
}

func newPromptBuilder(opts promptBuilderOpts) *promptBuilder {
	cfg := opts.cfg
	if cfg.AppConfig == nil {
		cfg.AppConfig = &config.Config{}
	}
	locator := opts.locator
	if locator == nil {
		locator = newPlanLocator(cfg)
	}
	return &promptBuilder{cfg: cfg, log: opts.log, locator: locator}
}

func (b *promptBuilder) TaskPrompt() string {
	return b.prependCodexTaskGuidance(b.replacePromptVariables(b.cfg.AppConfig.TaskPrompt))
}

func (b *promptBuilder) FirstReviewPrompt() string {
	return b.prependCodexReviewGuidance(b.replacePromptVariables(b.cfg.AppConfig.ReviewFirstPrompt))
}

func (b *promptBuilder) SecondReviewPrompt(prefix string) string {
	return prefix + b.prependCodexReviewGuidance(b.replacePromptVariables(b.cfg.AppConfig.ReviewSecondPrompt))
}

func (b *promptBuilder) CodexReviewPrompt(isFirst bool, claudeResponse string) string {
	return b.replaceVariablesWithIteration(b.cfg.AppConfig.CodexReviewPrompt, isFirst, claudeResponse)
}

func (b *promptBuilder) CodexEvaluationPrompt(codexOutput string) string {
	prompt := b.replacePromptVariables(b.cfg.AppConfig.CodexPrompt)
	return strings.ReplaceAll(prompt, "{{CODEX_OUTPUT}}", codexOutput)
}

func (b *promptBuilder) CustomReviewPrompt(isFirst bool, claudeResponse string) string {
	return b.replaceVariablesWithIteration(b.cfg.AppConfig.CustomReviewPrompt, isFirst, claudeResponse)
}

func (b *promptBuilder) CustomEvaluationPrompt(customOutput string) string {
	prompt := b.replacePromptVariables(b.cfg.AppConfig.CustomEvalPrompt)
	return strings.ReplaceAll(prompt, "{{CUSTOM_OUTPUT}}", customOutput)
}

// PlanPrompt renders the plan creation prompt. the description is substituted after the base variables,
// so placeholders in it stay literal: with --story it holds text of the epic.
func (b *promptBuilder) PlanPrompt() string {
	prompt := b.replaceBaseVariables(b.cfg.AppConfig.MakePlanPrompt)
	result := strings.ReplaceAll(prompt, "{{PLAN_DESCRIPTION}}", b.cfg.PlanDescription)
	return b.appendCommitTrailerInstruction(result)
}

// DesignPrompt renders the design creation prompt. the description is substituted after the base variables,
// so placeholders in it stay literal. it has no commit trailer: the design session makes no commit.
func (b *promptBuilder) DesignPrompt() string {
	prompt := b.replaceBaseVariables(b.cfg.AppConfig.MakeDesignPrompt)
	return strings.ReplaceAll(prompt, "{{PLAN_DESCRIPTION}}", b.cfg.PlanDescription)
}

// PlanReviewPrompt renders the plan review prompt for the given plan file.
// the plan path is explicit because the locator has no plan file in plan mode.
// the description is substituted after the base variables, so placeholders in it stay literal.
func (b *promptBuilder) PlanReviewPrompt(planFile, description string) string {
	return b.renderReviewPrompt(b.cfg.AppConfig.PlanReviewPrompt, planFile, description)
}

// DesignReviewPrompt renders the design review prompt for the given epic file. the template names
// the epic with {{PLAN_FILE}}, so it has the same variables as the plan review prompt.
func (b *promptBuilder) DesignReviewPrompt(epicFile, description string) string {
	return b.renderReviewPrompt(b.cfg.AppConfig.DesignReviewPrompt, epicFile, description)
}

// renderReviewPrompt fills a review prompt. the file is substituted before the base variables,
// which would otherwise put the plan of the locator there. the description comes last.
func (b *promptBuilder) renderReviewPrompt(template, file, description string) string {
	prompt := strings.ReplaceAll(template, "{{PLAN_FILE}}", file)
	prompt = b.replaceBaseVariables(prompt)
	return strings.ReplaceAll(prompt, "{{PLAN_DESCRIPTION}}", description)
}

// PlanRevisionPrompt renders the Go-side prompt that tells the planner to apply review findings in place.
// it is not a prompt file: make_plan.txt exits at once when the plan exists, so it cannot drive a revision.
func (b *promptBuilder) PlanRevisionPrompt(planFile, description, findings string) string {
	var sb strings.Builder
	sb.WriteString("Revise an existing implementation plan.\n\n")
	sb.WriteString("The plan file already exists at: " + planFile + "\n")
	if strings.TrimSpace(description) != "" {
		sb.WriteString("Plan goal: " + description + "\n")
	}
	sb.WriteString("\nRules:\n")
	sb.WriteString("- Read the plan file. Read the progress file " + b.getProgressFileRef() + " for earlier questions and answers.\n")
	sb.WriteString("- Apply only the findings listed below. Do not make other changes.\n")
	sb.WriteString("- Edit the plan file in place. Do not create a new file.\n")
	sb.WriteString("- Keep the plan format. The Task and Iteration keywords in section headers stay in English." +
		" Checkboxes belong only in Task sections.\n")
	sb.WriteString("- Do not emit PLAN_DRAFT or QUESTION signals.\n")
	sb.WriteString("- When the plan file is updated, end your response with " + status.PlanReady + ".\n")
	sb.WriteString("- Do not use markdown formatting in your response text.\n\n")
	sb.WriteString("Findings to apply:\n" + findings + "\n")
	return b.appendCommitTrailerInstruction(sb.String())
}

// DesignRevisionPrompt renders the Go-side prompt that tells the design session to apply review
// findings to the epic in place. it has no commit trailer: the revision session makes no commit.
func (b *promptBuilder) DesignRevisionPrompt(epicFile, description, findings string) string {
	var sb strings.Builder
	sb.WriteString("Revise an existing epic. An epic is a design document: the overall design," +
		" then one story per future implementation plan.\n\n")
	sb.WriteString("The epic file already exists at: " + epicFile + "\n")
	if strings.TrimSpace(description) != "" {
		sb.WriteString("Design task: " + description + "\n")
	}
	sb.WriteString("\nRules:\n")
	sb.WriteString("- Read the epic file. Read the progress file " + b.getProgressFileRef() + " for earlier questions and answers.\n")
	sb.WriteString("- Apply only the findings listed below. Do not make other changes.\n")
	sb.WriteString("- Edit the epic file in place. Do not create a new file and do not change any other file.\n")
	sb.WriteString("- Keep the epic format. These structural words stay in English: the Status row label, the headings" +
		" Goal, Non-goals, Today, Target architecture, Implementation stories, Open questions and Decision log," +
		" the \"### Story <id> —\" heading start, **Depends on:**, **Done when:** and **Note:**.\n")
	sb.WriteString("- Keep the story graph in a code block with a **Note:** line under it." +
		" The graph shows the same dependencies as the Depends on lines.\n")
	sb.WriteString("- Do not change the Status row.\n")
	sb.WriteString("- Do not change the autopilot story table between the <!-- autopilot:steps -->" +
		" and <!-- /autopilot:steps --> comments.\n")
	sb.WriteString("- Do not make a git commit.\n")
	sb.WriteString("- Do not emit PLAN_DRAFT or QUESTION signals.\n")
	sb.WriteString("- When the epic file is updated, end your response with " + status.PlanReady + ".\n")
	sb.WriteString("- Do not use markdown formatting in your response text.\n\n")
	sb.WriteString("Findings to apply:\n" + findings + "\n")
	return sb.String()
}

func (b *promptBuilder) FinalizePrompt() string {
	return b.replacePromptVariables(b.cfg.AppConfig.FinalizePrompt)
}
