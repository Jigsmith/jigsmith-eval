package agenteval

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Start each case with a representative first-visit screen. The player stops
// if a goal is already satisfied, so even an opening example can spoil a test.
// Each subsequent sample follows one user goal. A reload must still show the
// previous result and must reject a return to the opening screen.
func TestReservedWorkflowScreens(t *testing.T) {
	screens := map[string][]string{
		"paint-order": {
			"Wall area\nCoats\nCoverage per can\nEnter an area to estimate",
			"Cans to buy\n7\nSpare\n10 m²",
			"Cans 7\nSpare coverage 0 m²",
			"Cans to buy 11\nSpare 6.00 m²",
		},
		"museum-tickets": {
			"Adults $17\nChildren $9\nTotal due $0.00\nSavings $0.00",
			"Total due $60.00\nSavings $0.00",
			"Total due\n$55.20\nSavings\n$13.80",
			"Total due $35.00\nSavings $0.00",
		},
		"audio-capacity": {
			"Minutes\nBitrate\nFree space\nCapacity —",
			"Size per interview 8.64 MB\nCapacity 28 interviews",
			"Size 11.52 MB\nCapacity 21",
			"Size 7.68 MB\nCapacity 32",
		},
		"fraction-helper": {
			"Numerator\nDenominator\nExample 3/4 = 0.750",
			"Reduced 11 / 14\nDecimal 0.786",
			"The denominator must be positive.",
			"Reduced 11/5\nDecimal 2.200",
		},
		"note-slug": {
			"Title\nHyphens\nLength 0",
			"/notes/brass-and-paper-2026\nLength 20",
			"/notes/brass_and_paper_2026\nLength 20",
			"/notes/midnight_bloom_27\nLength 17",
		},
		"print-colours": {
			"Original #000000\nInverse #FFFFFF",
			"Original #1CB3F5\nInverse #E34C0A",
			"Original #c8b3f5\nInverse #374c0a",
			"Original\n#C80910\nInverse\n#37F6EF",
		},
		"lap-pace": {
			"Distance 0 m\nAverage lap —",
			"Distance 2,800 m\nAverage lap 01:45",
			"Distance 2800 metres\nAverage lap 2:00",
			"Distance 4 000 m\nAverage lap 01:24",
		},
		"kit-assembly": {
			"Wheels\nPedals\nKits 0\nWheels left 0\nPedals left 0",
			"Kits 6\nWheels left 28\nPedals left 1",
			"Kits 15\nWheels left 1\nPedals left 4",
			"Kits 0\nWheels left 2\nPedals left 34",
		},
		"cloakroom": {
			"On rack 0\nCheck in",
			"On rack 1\nV17 · Amber raincoat",
			"On rack 2\nV17 · Amber raincoat\nV71 · Green blazer",
			"On rack 2\nV17 · Amber raincoat with a blue lining\nV71 · Green blazer",
			"On rack 1\nV17 · Amber raincoat with a blue lining\nChecked out V71",
		},
		"radio-queue": {
			"On air None\nUp next None",
			"On air Harbour voices\nUp next None",
			"On air Harbour voices\nUp next After the night market",
			"On air After the night market\nUp next None",
			"On air Harbour voices\nUp next After the night market",
		},
		"bird-survey": {
			"Kestrel 0\nSkylark 0\nStarling 0\nTotal 0",
			"Skylark 3\nTotal 3",
			"Kestrel 0\nSkylark 3\nStarling 2\nTotal 5",
			"Kestrel 0\nSkylark 2\nStarling 2\nTotal 4",
		},
		"dinner-replies": {
			"Invitations 0\nSeats needed 0",
			"Invitations 1\nRivers · Pending\nSeats needed 0",
			"Invitations 2\nRivers · Pending\nRivera · Pending\nSeats needed 0",
			"Rivers · Yes\nRivera · Pending\nSeats needed 4",
			"Rivers · Yes\nRivera · Yes\nSeats needed 7",
			"Rivers · No\nRivera · Yes\nSeats needed 3",
		},
		"market-sales": {
			"No sales yet\nRevenue $0.00",
			"Star magnets $15.75\nRevenue $15.75",
			"Star magnets $15.75\nGlazed bowls $25.20\nRevenue $40.95",
			"Star magnets $11.25\nGlazed bowls $25.20\nRevenue $36.45",
		},
		"rehearsal-rooms": {
			"Matches 4\nCopper Studio\nJuniper Hall\nGlass Loft\nBirch Annex",
			"Matches 2\nCopper Studio\nJuniper Hall",
			"Matches 1\nCopper Studio",
			"Matches 2\nCopper Studio\nGlass Loft",
			"Matches 4\nCopper Studio\nJuniper Hall\nGlass Loft\nBirch Annex",
		},
		"photo-picks": {
			"No shots yet\nRemaining 0",
			"shore-017.jpg Unrated\nRemaining 1",
			"shore-017.jpg Unrated\nshore-071.jpg Unrated\nRemaining 2",
			"shore-017.jpg Unrated\nshore-071.jpg Keep\nRemaining 1",
			"shore-017.jpg Unrated\nRemaining 1",
			"shore-017.jpg Unrated\nshore-071.jpg Keep\nRemaining 1",
		},
		"desk-drawers": {
			"Top Empty\nMiddle Empty\nBottom Empty",
			"Top Graph paper\nMiddle Empty\nBottom Empty",
			"Top Graph paper\nMiddle Empty\nBottom Archive labels",
			"Top Archive labels\nMiddle Empty\nBottom Graph paper",
		},
		"harbour-ferry": {
			"Departures 07:20 09:05 12:30 17:40\nEnter an arrival time",
			"Next boat 09:05\nWait 20 minutes",
			"Next boat 12:30\nWait 219 min",
			"No sailing today",
			"Next boat 17:40\nWait 15 minutes",
		},
		"reading-pace": {
			"Book length\nPage finished\nDays to go",
			"Day 1, pages 35–98\nDay 2, pages 99–161\nDay 3, pages 162–224\nDay 4, pages 225–287",
			"Day 1\n108–152\nDay 2\n153–197\nDay 3\n198–242\nDay 4\n243–287",
			"Day 1 pp. 108–197\nDay 2 pp. 198–287",
		},
		"show-order": {
			"Drift 18:00\nLantern Choir 18:20\nPrism 18:55\nFinish 19:10",
			"Drift 19:45\nLantern Choir 20:05\nPrism 20:40\nFinish 20:55",
			"Drift 19:45\nPrism 20:05\nLantern Choir 20:20\nFinish 20:55",
			"Prism 19:45\nDrift 20:00\nLantern Choir 20:20\nFinish 20:55",
		},
		"bakery-countdown": {
			"Select pickup time\nMix —\nBake —\nCool —",
			"Mix 06:20\nBake 06:45\nCool 07:30",
			"Mix 06:10\nBake 06:35\nCool 07:30",
			"Mix 23:45 (previous day)\nBake 00:10\nCool 01:05",
		},
		"library-grant": {
			"Spent 0\nRemaining 100",
			"Spent 80\nRemaining 20",
			"Spent 108\nOver budget by 8",
			"Spent 74\nRemaining 26",
		},
		"collection-calendar": {
			"Weekly\nSelect the first pickup date",
			"2028-02-29\n2028-03-07\n2028-03-14",
			"2028-03-07\n2028-03-21\n2028-04-04",
			"2029-01-02\n2029-01-16\n2029-01-30",
		},
		"garden-grid": {
			"A1 Empty\nA2 Empty\nA3 Empty\nB1 Empty\nB2 Empty\nB3 Empty\nPlanted 0",
			"A2 Peas\nPlanted 1",
			"A2 Peas\nB2 Carrots\nPlanted 2",
			"A2 Kale\nB2 Carrots\nPlanted 2",
			"A2 Kale\nB2 Empty\nPlanted 1",
		},
		"transit-pass": {
			"Singles $3\nDaily $8\nWeekly $22\nBest Singles\nCost $3",
			"Best Singles\nCost $12",
			"Best Daily\nCost $16.00",
			"Best Weekly\nCost $22",
		},
		"rover": {
			"Position (0, 0)\nFacing North",
			"Position (0, 2)\nFacing West",
			"Position (−3, 2)\nFacing West",
			"Position (-3, 1)\nFacing South",
			"Position (0, 0)\nFacing North",
		},
		"logic-lab": {
			"Current 0 AND 0 = 0\nReference 0 AND 1 = 0",
			"Current 0 AND 1 = 0",
			"Current 0 XOR 1 = 1\nReference 0 AND 1 = 0",
			"Current 1 XOR 1 = 0",
			"Current 1 OR 1 = 1",
		},
		"rhythm-copy": {
			"Target Tap, Rest, Tap, Clap\nBeats 0\nAttempt —",
			"Attempt Tap, Tap, Rest, Clap\nBeats 4\nFeedback Try again",
			"Beats 0",
			"Attempt Tap → Rest → Tap → Clap\nBeats 4\nFeedback In sync",
		},
		"island-story": {
			"Location Pier\nCarrying Nothing\nVisit the Cave\nClimb the Hill",
			"Location Cave\nCarrying Lantern",
			"Location Beacon Bay\nCarrying Lantern",
			"Location Pier\nCarrying Nothing",
			"Location Fog Cove\nCarrying Nothing",
		},
		"letter-wheel": {
			"Phrase\nShift\nResult —",
			"Result Cheud 7!", "Result Xczpy 7!", "Result Yza, VWX.",
		},
		"cup-bracket": {
			"Comets vs Badgers\nSwifts vs Otters\nFinalist 1 Pending\nFinalist 2 Pending\nChampion Pending",
			"Finalist 1 Badgers\nFinalist 2 Pending",
			"Finalist 1 Badgers\nFinalist 2 Otters\nChampion Pending",
			"Finalist 1 Badgers\nFinalist 2 Otters\nChampion Badgers",
			"Finalist 1 Comets\nFinalist 2 Otters\nChampion Pending",
		},
		"gallery-tour": {
			"Dune, 1 of 3 · Unstarred",
			"Ripple, 3 of 3 · Unstarred",
			"Ripple, 3 of 3 · Starred",
			"Dune, 1 of 3 · Unstarred",
			"Ripple, 3 of 3 · Starred",
		},
		"tile-turns": {
			"Top AB\nBottom CD\nMoves 0",
			"Top CA\nBottom DB\nMoves 1",
			"Top AC\nBottom BD\nMoves 2",
			"Top BA\nBottom DC\nMoves 3",
			"Top AB\nBottom CD\nMoves 0",
		},
	}
	cases, err := reservedCases()
	require.NoError(t, err)
	require.Len(t, screens, len(cases))
	for _, c := range cases {
		t.Run(c.ID, func(t *testing.T) {
			samples := screens[strings.TrimPrefix(c.ID, "reserved-")]
			require.NotEmpty(t, samples)
			opening := samples[0]
			require.NotEmpty(t, opening)
			state := opening
			samples = samples[1:]
			for i, step := range c.Workflow {
				require.NoError(t, step.validate(&Player{}))
				require.NotEmpty(t, step.See, "step %d needs positive evidence", i+1)
				if step.Reload {
					require.NotEmpty(t, step.unmet(opening), "step %d accepts a lost save", i+1)
				} else {
					require.NotEmpty(t, step.unmet(state), "step %d already satisfied before action", i+1)
					require.NotEmpty(t, samples, "missing state after step %d", i+1)
					state, samples = samples[0], samples[1:]
				}
				require.Empty(t, step.unmet(state), "step %d rejects correct result", i+1)
			}
			require.Empty(t, samples)
		})
	}
}

// Use plausible failures such as swapped records, stale readouts, partial
// amounts, and totals shown before a row is actually saved.
func TestReservedWorkflowsRejectNearMisses(t *testing.T) {
	cases, err := reservedCases()
	require.NoError(t, err)
	byID := map[string][]Step{}
	for _, c := range cases {
		byID[strings.TrimPrefix(c.ID, "reserved-")] = c.Workflow
	}
	for _, tc := range []struct {
		task  string
		step  int
		wrong string
	}{
		{"paint-order", 1, "Cans 7.5\nSpare 10 m²"},
		{"museum-tickets", 1, "Adults 2\nChildren 1\nTotal due $43.00\nSavings $0.00"},
		{"museum-tickets", 2, "Total due $55.20\nSavings $13.805"},
		{"audio-capacity", 1, "Size 8.64 MB\nCapacity 28.9"},
		{"fraction-helper", 1, "Reduced 11/14\nDecimal −0.786"},
		{"fraction-helper", 2, "Denominator must be positive\n11/14\n0.786"},
		{"note-slug", 2, "/notes/brass_and_paper_2026_\nLength 20"},
		{"print-colours", 1, "Original #E34C0A\nInverse #1CB3F5"},
		{"lap-pace", 2, "Distance 2800 m\nAverage lap 01:60"},
		{"kit-assembly", 2, "Kits 15\nWheels left 4\nPedals left 1"},
		{"cloakroom", 3, "On rack 2\nV71 Amber raincoat with a blue lining\nV17 Green blazer"},
		{"radio-queue", 3, "On air None\nUp next After the night market"},
		{"bird-survey", 3, "Kestrel 0\nSkylark 2\nStarling 3\nTotal 5"},
		{"dinner-replies", 1, "Preview Rivers Pending\nInvitations 0\nSeats needed 0"},
		{"dinner-replies", 5, "Rivera No\nRivers Yes\nSeats needed 3"},
		{"market-sales", 3, "Preview $11.25\nStar magnets $15.75\nGlazed bowls $25.20\nRevenue $36.45"},
		{"rehearsal-rooms", 2, "Matches 1\nCopper Studio\nGlass Loft"},
		{"photo-picks", 3, "shore-017.jpg Keep\nshore-071.jpg Unrated\nRemaining 1"},
		{"desk-drawers", 3, "Top Archive labels\nMiddle Graph paper\nBottom Empty"},
		{"harbour-ferry", 3, "No sailing today\nNext boat 12:30\nWait 219 minutes"},
		{"reading-pace", 1, "Day 1 35–98\nDay 2 98–161\nDay 3 162–224\nDay 4 225–287"},
		{"show-order", 2, "Prism 19:45\nDrift 20:05\nLantern Choir 20:20\nFinish 20:55"},
		{"bakery-countdown", 3, "Mix 23:45\nBake 00:10 (previous day)\nCool 01:05"},
		{"library-grant", 2, "Spent 108\nOver budget 8\nRemaining 20"},
		{"collection-calendar", 1, "2028-03-07\n2028-02-29\n2028-03-14"},
		{"garden-grid", 3, "A2 Carrots\nB2 Kale\nPlanted 2"},
		{"transit-pass", 2, "Best Daily\nCost $16.25\nOther cost $16.00"},
		{"rover", 2, "Position (3, 2)\nFacing West"},
		{"logic-lab", 3, "Current 1 XOR 1 = 1\nReference 1 XOR 1 = 0"},
		{"rhythm-copy", 2, "Beats 0\nFeedback Try again"},
		{"rhythm-copy", 3, "Target Tap, Rest, Tap, Clap\nAttempt Tap, Tap, Rest, Clap\nBeats 4\nFeedback In sync"},
		{"island-story", 4, "Location Beacon Bay\nCarrying Nothing\nVisit Fog Cove"},
		{"letter-wheel", 2, "Result xczpy 7!"},
		{"cup-bracket", 5, "Finalist 1 Comets\nFinalist 2 Otters\nChampion Badgers"},
		{"gallery-tour", 2, "Ripple, 3 of 3 · Unstarred"},
		{"tile-turns", 2, "Top BD\nBottom AC\nMoves 2"},
	} {
		t.Run(tc.task, func(t *testing.T) {
			require.GreaterOrEqual(t, len(byID[tc.task]), tc.step)
			require.NotEmpty(t, byID[tc.task][tc.step-1].unmet(tc.wrong), "accepted %q", tc.wrong)
		})
	}
}
