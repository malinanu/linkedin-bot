#!/usr/bin/env bash
# Creates/updates the GitHub Environment "production" from a local .env.
# Values are sent to `gh` on stdin, never echoed or put on the command line.
#
#   scripts/github-env-setup.sh [.env] [path/to/ci_private_key]
#
# Safe to re-run (rotates values). Empty values are skipped (GitHub variables can't be empty);
# the VPS_* deploy target is printed as a to-do until it is filled in .env.
set -euo pipefail

ENV_FILE="${1:-.env}"
CI_KEY="${2:-$HOME/.ssh/linkedin-bot-ci}"
ENVIRONMENT=production
REPO="$(gh repo view --json nameWithOwner -q .nameWithOwner)"

SECRETS=(DATABASE_URL ADMIN_PASSWORD TOKEN_ENCRYPTION_KEY LINKEDIN_CLIENT_SECRET GEMINI_API_KEY ANTHROPIC_API_KEY SMTP_PASS)
VARIABLES=(APP_BASE_URL BOT_PORT ADMIN_USER LINKEDIN_CLIENT_ID LINKEDIN_API_VERSION LLM_PROVIDER GEMINI_MODEL ANTHROPIC_MODEL
           MODE DRY_RUN TIMEZONE PROJECT_TIMES NEWS_TIMES POLL_DAYS POLL_TIMES POLL_DURATION DRAFT_LEAD REVIEW_GRACE
           REPEAT_PROJECTS NEWS_FEEDS DEFAULT_HASHTAGS SMTP_HOST SMTP_PORT SMTP_USER ALERT_FROM ALERT_TO DEPLOY_PATH)
PLACEHOLDERS=(VPS_HOST VPS_USER VPS_PORT VPS_KNOWN_HOSTS)

# Read KEY=VALUE lines without evaluating them as shell.
declare -A VAL
while IFS= read -r line || [ -n "$line" ]; do
  [[ "$line" =~ ^([A-Z_][A-Z0-9_]*)=(.*)$ ]] || continue
  VAL["${BASH_REMATCH[1]}"]="${BASH_REMATCH[2]}"
done < "$ENV_FILE"

echo "Repo: $REPO · environment: $ENVIRONMENT"
gh api -X PUT "repos/$REPO/environments/$ENVIRONMENT" --silent

for k in "${SECRETS[@]}"; do
  v="${VAL[$k]:-}"
  if [ -n "$v" ]; then printf '%s' "$v" | gh secret set "$k" --env "$ENVIRONMENT" --repo "$REPO" && echo "  secret   $k"
  else echo "  skip     $k (empty)"; fi
done

if [ -f "$CI_KEY" ]; then
  gh secret set VPS_SSH_KEY --env "$ENVIRONMENT" --repo "$REPO" < "$CI_KEY" && echo "  secret   VPS_SSH_KEY"
else
  echo "  skip     VPS_SSH_KEY ($CI_KEY not found)"
fi

for k in "${VARIABLES[@]}"; do
  v="${VAL[$k]:-}"
  if [ -n "$v" ]; then printf '%s' "$v" | gh variable set "$k" --env "$ENVIRONMENT" --repo "$REPO" && echo "  variable $k"
  else echo "  skip     $k (empty)"; fi
done

# Deploy target: set when present in .env, otherwise listed as a to-do (deploy job skips until set).
for k in "${PLACEHOLDERS[@]}"; do
  v="${VAL[$k]:-}"
  if [ -n "$v" ]; then printf '%s' "$v" | gh variable set "$k" --env "$ENVIRONMENT" --repo "$REPO" && echo "  variable $k"
  else echo "  todo     $k (set later: gh variable set $k --env $ENVIRONMENT)"; fi
done
