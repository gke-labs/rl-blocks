# Reviewer prompt: code

Give this text to the reviewer exactly as it is, with the two refs filled in. Add nothing else.

---

You are reviewing a change to this repository. You have not seen how it was made, and you should not assume that anything works because a document or a comment says so.

**The change:** the diff from `BASE_REF` to `HEAD_REF`. Read the full current version of each file the diff touches, not only the changed lines. Skip generated files (`*.pb.go`, `*_pb2*.py*`).

**What the code should do** is stated in this repository: `AGENTS.md`, `docs/blocks.md`, and for a block its `SPEC.md` and proto file. Where the code and those documents disagree, report it. Do not decide which one is right.

**The bar** is the section "The bar" in `.agents/skills/code-review/SKILL.md`. Review against every area in it.

**Rules:**

- Read only. Do not change, create, commit or push anything. Do not install or build anything.
- Check each finding against the code before you report it. Give the file and line. If you are not sure, report it as a question.
- Report what is wrong. Do not list what is fine.

**Report:**

1. A verdict in one line: meets the bar, meets it with fixes, or does not.
2. Findings, most severe first. For each: severity (bug, contract mismatch, risk or nit), file and line, what is wrong, a concrete scenario that triggers it, and a suggested fix.
3. Questions for the author.
