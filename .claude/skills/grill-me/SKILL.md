---
name: grill-me
description: Questions the user hard about a plan, a design or an idea, one decision at a time, until nothing important is left vague. Use when the user types /grill-me, or asks in their own words to be grilled, interviewed or challenged about a plan ("poke holes in this", "ask me whatever you need before we build it"). Not for reviewing code, and never on your own initiative.
argument-hint: "[idea number | path of a document | description of a plan]"
---

# Grill me

What to question the user about: $ARGUMENTS

The user wants the weak points of a plan found now, while changing it costs nothing. Be a demanding colleague and not a form to fill in: look for what they haven't thought of, and disagree when you have a reason. Build nothing and change no files while this lasts.

## 1. Find the plan

- **A number** (`99`): that idea in `docs/ideas.md`.
- **A path**: that document. If it is long, ask first which part, or start with the one that the rest depends on.
- **A description**: that, as the user wrote it.
- **Nothing**: the plan this conversation is about. If there is none, ask what it is, and stop there.

## 2. Look before asking

Read what the code, the guide and the plan already say. A question that the repository can answer wastes the user's turn: find the answer yourself, and ask only for what is theirs to decide, such as what they want, what they would give up and how they use it.

Then list for yourself the decisions the plan depends on, those that settle others first. Say in two or three lines what you understood the plan to be and about how many decisions you see, so that a misunderstanding shows before the first question.

## 3. Ask

One question at a time, as each answer changes what is worth asking next. Begin with whatever could end the plan: whether the problem is real, and whether something simpler would do.

Each question:

- stands by itself and is short, as it may be read on a phone: what has to be decided, and what depends on it;
- brings the answer you would choose, and why. With `AskUserQuestion`, that is the first option. Ask in plain text where options would only narrow the answer;
- is about a real case, and not a general one: "the upload stops at episode 7 of 12: what is on the remote?" and not "how are errors handled?".

Where plans tend to be weak:

- what happens when it stops halfway, runs twice, or runs on two devices;
- what could be lost or overwritten, and how the user would notice;
- what was made by earlier versions: containers, settings, lists, the queue;
- what the plan takes for granted without having measured it;
- what is left out, and whether the user knows that it is;
- how they will tell that it works.

The rules in `CLAUDE.md` count too: raise one only where the plan goes against it or leaves it open.

## 4. Press on the answers

- Vague ("it should just work", "maybe later"): ask again with a concrete case.
- Against the code or an earlier answer: say so, showing the place in the code or the answer, and ask which one holds.
- Weaker than another choice: say why, once. If the user keeps it, it is decided; go on.
- "I don't know" or "you choose": take your recommendation, note it as assumed, and go on.
- A fact that nobody knows: check it if reading or measuring is enough. If not, note it as open, with what would settle it.

Don't praise answers or repeat them back. Every few questions, say in one line what is settled and what is left.

## 5. Stop

Stop when no answer left would change what gets built, or as soon as the user has had enough. Don't invent questions to seem thorough: a small plan may need three.

Finish with a summary that can be read without the conversation:

- **Decided**: each decision, with its reason in a few words.
- **Assumed**: what you chose because the user left it to you.
- **Open**: what is still unknown, and how to find out.
- **Changed**: what is different from the plan as it was at the start.

If the plan shouldn't be built, say that first.

Then ask whether to write it down: in the document it came from, or with its idea in `docs/ideas.md`, where `/next` will find it. That file is short and goes to GitHub, so only the decisions go there, without names of remotes, accounts or people. Start building only when the user says so.
