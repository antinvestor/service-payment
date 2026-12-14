// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package documents

// Notice tones.
const (
	ToneInfo = "info" // neutral: a plan in progress
	ToneOK   = "ok"   // settled: paid in full, refunded
	ToneWarn = "warn" // needs attention: overdue, a refund pending
	ToneBad  = "bad"  // gone wrong: a missed instalment
)

// Entry states: the CSS class and PDF colour of a schedule row's status.
const (
	EntryPaid     = "paid"
	EntryPartPaid = "part_paid"
	EntryDue      = "due"
	EntryMissed   = "missed"
	EntryUpcoming = "upcoming"
	EntryEnded    = "ended"
)

// Notice is a one-line message with a tone.
type Notice struct {
	Text string
	Tone string
}

// Plan is an invoice's payment plan section: the six facts every plan
// shows (docs/layaway.md §5), already worded and formatted.
type Plan struct {
	Label string // "Layaway"
	Item  string // what is being bought
	// PaidPercent is the share paid, 0 to 100; Progress its text
	// equivalent: "KES 6,000.00 of 12,000.00 paid".
	PaidPercent int
	Progress    string
	// Balance is what is left to pay ("" once the plan has ended).
	Balance string
	// Next is the next payment ("Instalment 3 of 4 · KES 3,000.00 due 18
	// Dec 2026"), or the overdue notice when Overdue.
	NextLabel string
	Next      string
	Overdue   bool
	// Goods is "Reserved for you until …" or "Starts when paid in full".
	Goods string
	// Note explains a flexible plan's targets.
	Note string
	// ShowTargets adds the cumulative target column (flexible plans).
	ShowTargets bool
	Entries     []PlanEntry
	Payments    []PlanPayment
	// Contact tells the customer who can change the plan.
	Contact string
}

// PlanEntry is one row of the schedule.
type PlanEntry struct {
	N       int
	Label   string // "Deposit", "Instalment 2"
	DueDate string
	Amount  string
	Target  string // cumulative total due by DueDate
	Status  string // "Paid", "Part paid", "Due", "Missed", "Upcoming"
	State   string // Entry* constant
}

// Paid reports whether the entry is paid (the page marks it with a tick).
func (e PlanEntry) Paid() bool { return e.State == EntryPaid }

// PlanPayment is one payment received on the plan.
type PlanPayment struct {
	Number string
	Date   string
	Amount string
}
