package darkpawns

import "testing"

func TestProvisionTask(t *testing.T) {
	bought := BreadTask{PurchaseVerified: true}
	for _, tc := range []struct {
		name  string
		state ProvisionTask
		want  ErrandPhase
	}{
		{"market before bakery", ProvisionTask{AtFountain: true}, Explore},
		{"at bakery", ProvisionTask{BreadTask: BreadTask{AtShop: true}}, Purchase},
		{"leave shop after buying", ProvisionTask{BreadTask: BreadTask{AtShop: true, PurchaseVerified: true}}, SeekWater},
		{"home without water", ProvisionTask{BreadTask: BreadTask{AtHome: true, PurchaseVerified: true}}, SeekWater},
		{"at fountain", ProvisionTask{BreadTask: bought, AtFountain: true}, Refill},
		{"left without filling", ProvisionTask{BreadTask: bought}, SeekWater},
		{"full at fountain", ProvisionTask{BreadTask: bought, AtFountain: true, RefillVerified: true}, ReturnHome},
		{"delivered", ProvisionTask{BreadTask: BreadTask{AtHome: true, PurchaseVerified: true}, RefillVerified: true}, WaitForPlayer},
		{"left after arrival", ProvisionTask{BreadTask: bought, RefillVerified: true}, ReturnHome},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.state.Directive()
			if err != nil || got.Phase != tc.want || got.Instruction == "" {
				t.Fatalf("got %+v %v, want %s", got, err, tc.want)
			}
		})
	}
	if _, err := (ProvisionTask{RefillVerified: true}).Directive(); err == nil {
		t.Fatal("accepted refill before purchase")
	}
}

func TestErrandPlanReceipts(t *testing.T) {
	a := ErrandStop{Key: "letter", Travel: Directive{"FIND", "Go to the post office."}, Action: Directive{"POST", "Mail the letter."}}
	b := ErrandStop{Key: "parcel", Here: true, Travel: a.Travel, Action: Directive{"COLLECT", "Collect the parcel."}}
	plan := ErrandPlan{a, b}
	if d, ok, err := plan.Next(nil); err != nil || !ok || d != a.Travel {
		t.Fatalf("start: %+v %v", d, err)
	}
	if d, ok, err := plan.Next([]string{"letter"}); err != nil || !ok || d != b.Action {
		t.Fatalf("second: %+v %v", d, err)
	}
	if d, ok, err := plan.Next([]string{"letter", "parcel"}); err != nil || ok || d != (Directive{}) {
		t.Fatal("completion emitted an instruction")
	}
	for _, bad := range [][]string{{"parcel"}, {"letter", "letter"}, {"letter", "parcel", "extra"}} {
		if _, ok, err := plan.Next(bad); err == nil || ok {
			t.Fatalf("accepted %v", bad)
		}
	}
	for _, invalid := range []ErrandPlan{nil, {a, a}, {a, {Key: "invalid"}}} {
		if _, ok, err := invalid.Next(nil); err == nil || ok {
			t.Fatalf("accepted %+v", invalid)
		}
	}
}
