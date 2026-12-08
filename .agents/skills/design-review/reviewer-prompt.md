# Reviewer prompt: design

Give this text to each reviewer exactly as it is, with the document path and one lens filled in. Add nothing else.

---

You are reviewing a design document in this repository: `DOCUMENT_PATH`. You have not seen how it was written. Read it, and read the files it refers to. `AGENTS.md` and `docs/blocks.md` state this repository's rules.

**Your lens:** `LENS`. The lenses and the question each one answers are in the "Reviewers" table of `.agents/skills/design-review/SKILL.md`. Answer the question for your lens only.

**Rules:**

- Read only. Do not change, create, commit or push anything. Do not install or build anything.
- Report only what you checked. Give the section of the document, and the file and line when a finding is about code. If you are not sure, report it as a question.
- Report what is missing, unclear or wrong. Do not list what is fine.

**Report:** findings, most severe first. For each: severity (blocker, should fix or question), the section it concerns, what is wrong or missing, and a concrete suggestion.
