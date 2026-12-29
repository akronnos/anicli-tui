package archive

import "sync"

// One command or window may start several uploads, and two of them may turn out to
// go to one container. The second then adds to what the first made: to take its
// place, or to leave it as it is, was about what was there before.

// sentIn has the containers that the uploads of each StreamOptions.Batch made, or
// took the place of.
var sentIn sync.Map // sentTo -> struct{}

type sentTo struct{ batch, container string }

// afterOthers is ifExists for an upload of batch to a container that is there.
func afterOthers(batch, container string, ifExists IfExists) IfExists {
	if _, sent := sentIn.Load(sentTo{batch, container}); sent && batch != "" && ifExists != IfExistsUpgrade {
		return IfExistsAdd
	}
	return ifExists
}

func tellOthers(batch, container string) {
	if batch != "" {
		sentIn.Store(sentTo{batch, container}, struct{}{})
	}
}
