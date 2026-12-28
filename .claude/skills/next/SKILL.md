---
name: next
description: Starts on an aniCLI idea, either one from docs/ideas.md by its number or a new one from its description. Use when the user types /next, or picks an idea by number in their own words ("let's do 77"). Never start on an idea that the user didn't pick.
argument-hint: "[number | description of a new idea]"
---

# Next idea

What the user picked: $ARGUMENTS

`docs/ideas.md` has the ideas and the rules for their numbers. Read it first, all of it.

## 1. Find the idea

- **Nothing picked**: show the open ideas in a short list, by group, with number and title, and the one you would do next and why. Stop there.
- **A number** (`90`): that idea.
  - Already done: say so and how to use it, and stop.
  - Set aside: say why. Go on only if the reason no longer holds.
  - Not in the file: say so, and stop. Don't guess which one was meant.
- **A number and more text** (`90 only in Compare`): that idea, changed as the text says. Some anime have numbers for names ("86", "91 Days"): if the text isn't about the idea with that number, it is a description.
- **Several numbers** (`90 77`): one after the other, in the order given, kept apart so that each can have its own commit.
- **A description**: look for it in the file first. If it is there, under any heading, treat it as that number and say so. If it is new, add it to the open ideas with the next free number, in the user's sense and not a wider one, and start on it.

## 2. Look before building

- See `git status` first. Work that isn't committed may be of an earlier idea or of another session: leave it as it is, and keep yours apart from it.
- Read what the guide and the code say about it today. The idea may be old, and part of it built since.
- Check that it is worth it, by measuring or by reproducing the problem on the real case, only reading. If the reason for the idea turns out wrong, don't build it: report what you found, move it to **Set aside** with the reason, and propose another.

## 3. Build it whole

- Don't ask about design. Take the choice you would recommend, and name it in the report. Ask only when a wrong guess would delete something or waste most of the work.
- Both front ends where it makes sense, both languages, narrow screens, tests, and the section of `docs/guide.md`.
- Make deliberate mistakes in the new code to see that the tests notice them.
- Try it live as the user would, at 42x37 and 42x21 too. Only read from the user's remotes, accounts, lists and files: whatever writes, deletes, signs in or syncs is tried on made-up ones.
- Run the tests of every package that changed, and the race detector on what runs at the same time. Then rebuild `./anicli`.

## 4. Keep the list up to date

In `docs/ideas.md`, move the idea to **Done** in a few words, add the ideas that came up while working, each with its own number, and update "Suggested next". An idea that was built only in part stays open, saying what is left.

## 5. Report

Short, in plain words, and complete by itself: what changed and how to use it, the choices you made, what it doesn't do or wasn't tried, the new ideas with their numbers, and what you would do next.

Commit only when the user says so, and never push: `/next` alone isn't a yes to committing what came before. End by asking whether to commit, in a paragraph of its own that names each commit.
