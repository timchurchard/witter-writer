// Package seed provides the base Layer 3 documents every new user starts
// with. Rebuilds replay events on top of these files.
package seed

// Files returns the default seed documents (the bakery story) keyed by path
// relative to layer3_live.
func Files() map[string]string { return ForUser("") }

// ForUser returns the seed documents for a user, keyed by path relative to
// layer3_live. Known demo users get their own story; everyone else gets the
// bakery story. Every set uses the same file layout.
func ForUser(userID string) map[string]string {
	switch userID {
	case "bob":
		return lighthouse()
	case "default":
		return garden()
	}
	return bakery()
}

func bakery() map[string]string {
	return map[string]string{
		"book/outline.md": `# Outline

## Chapter 1: The Bakery Job
Felix takes a temporary job at Marta's bakery to pay off a debt. He meets
Odile, the head baker, who distrusts him on sight.

## Chapter 3: The Locked Cellar
Felix finds a locked cellar door beneath the bakery. Odile warns him off, but
a key turns up in a bag of flour. He decides to wait until night.

## Chapter 5: The Night Delivery
Felix makes an unscheduled delivery across town and learns who the cellar
belongs to. The chapter ends with Odile following him.
`,
		"book/chapter_01.md": `# Chapter 1: The Bakery Job

Felix pushed open the bakery door with his shoulder, both hands full of
borrowed aprons. The smell of warm rye hit him first, then the glare from the
woman at the ovens.

"You're the new one," said Odile. It was not a question.
`,
		"book/chapter_03.md": `# Chapter 3: The Locked Cellar

Behind the flour sacks, half hidden by a shelf of cooling racks, Felix found a
door he had not noticed before. It had no handle, only an old iron lock.
`,
		"book/chapter_05.md": `# Chapter 5: The Night Delivery

Felix tied the last box with string and checked the address again. Nobody
delivered at this hour, which was exactly why he had been asked to.
`,
		"todos.md": "# Todos\n",
		"inbox.md": "# Inbox\n",
	}
}

// lighthouse is a sci-fi story for the demo user bob.
func lighthouse() map[string]string {
	return map[string]string{
		"book/outline.md": `# Outline

## Chapter 1: The Relief Shift
Ines Okafor arrives at Beacon Station, a deep-space relay, to cover a
six-month shift. The outgoing keeper, Tobias, leaves in a hurry and will not
say why.

## Chapter 3: The Silent Channel
Ines finds a channel on the relay that logs traffic from no known ship. The
station AI, Wick, insists it is a fault. She does not believe it.

## Chapter 5: The Signal Answers
Ines sends a reply down the silent channel. Something sends one back, in her
own voice.
`,
		"book/chapter_01.md": `# Chapter 1: The Relief Shift

The shuttle docked with a clunk that Ines felt in her teeth. Beacon Station
hung in the dark with every light on, which she would later realise was the
first thing wrong with it.

"Keeper Okafor," said Wick, from a speaker she could not see. "Tobias has
asked me to say goodbye on his behalf."
`,
		"book/chapter_03.md": `# Chapter 3: The Silent Channel

The log scrolled past at three in the morning, station time: channel nine,
inbound, forty seconds of something that was not static. Ines ran it again.
The timestamp was tomorrow's.
`,
		"book/chapter_05.md": `# Chapter 5: The Signal Answers

Ines typed four words and deleted them twice. Then she held the transmit key
down and said them aloud instead, because the silence on channel nine had
started to feel like it was listening.
`,
		"todos.md": "# Todos\n",
		"inbox.md": "# Inbox\n",
	}
}

// garden is a gentle cosy mystery for the default demo user.
func garden() map[string]string {
	return map[string]string{
		"book/outline.md": `# Outline

## Chapter 1: The Allotment
Widowed retired teacher Hazel Brightwater inherits her late husband's
allotment, plot 14, and a feud with the neighbouring plot-holder, Mr Penhale.

## Chapter 3: The Buried Tin
While digging potatoes Hazel turns up a biscuit tin containing a wartime
ration book and a key. Mr Penhale very much wants it back.

## Chapter 5: The Open Day
At the village open day Hazel finds the lock the key fits, inside the old
potting shed nobody has opened for forty years.
`,
		"book/chapter_01.md": `# Chapter 1: The Allotment

Hazel Brightwater stood at the gate of plot 14 in her good shoes, which was
her first mistake. The second was the rhubarb, which had clearly been waiting
for her.

"That's Arthur's patch," said the man at the next plot, without looking up.
"Was Arthur's."
`,
		"book/chapter_03.md": `# Chapter 3: The Buried Tin

The fork struck something that was not a stone. Hazel knelt, brushed away the
soil with her glove, and uncovered the corner of a tin painted with faded
roses. It was rusted shut, and it was heavier than a biscuit tin had any right
to be.
`,
		"book/chapter_05.md": `# Chapter 5: The Open Day

Bunting hung between the sheds and somebody had brought a trestle table of
lemon drizzle. Hazel walked the long way round to the potting shed at the back
of the site, the key warm in her coat pocket.
`,
		"todos.md": "# Todos\n",
		"inbox.md": "# Inbox\n",
	}
}
