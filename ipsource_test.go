package netmon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/tracking"
)

func ipRequest() spi.DataRequest {
	return spi.DataRequest{From: minute(0), To: minute(600), MaxPoints: 500, Location: time.UTC}
}

func TestQueryIpChanges_IsATimeForEachChangeLabeledWithTheNewAddresses(t *testing.T) {
	repo := &trafficRepo{transitions: tracking.ResultOrError[tracking.Transitions]{Result: tracking.Transitions{
		Start: "10.0.0.1",
		Items: []tracking.Transition{
			{Time: minute(100), Value: "10.0.0.2"}, {Time: minute(200), Value: ""}, {Time: minute(300), Value: "10.0.0.3,fd00::1"},
			{Time: minute(900), Value: "10.0.0.9"},
		},
	}}}

	response, err := queryIpChanges(context.Background(), repo, ipRequest(), minute(1000))

	if err != nil {
		t.Fatal(err)
	}

	if q := repo.transitionsQuery; q.Field != "IpAddresses" || !q.From.Equal(minute(0)) || !q.To.Equal(minute(600)) {
		t.Errorf("the addresses over the range: %+v", q)
	}

	wantTimes := []float64{float64(minute(100).Unix()), float64(minute(200).Unix()), float64(minute(300).Unix())}
	wantLabels := []string{"10.0.0.2", "No address", "10.0.0.3, fd00::1"}

	if len(response.Times) != 3 || len(response.Labels) != 3 {
		t.Fatalf("a change after the range is not in it: %+v", response)
	}

	for i := range wantTimes {
		if response.Times[i] != wantTimes[i] || response.Labels[i] != wantLabels[i] {
			t.Errorf("change %d: %v %q, want %v %q", i, response.Times[i], response.Labels[i], wantTimes[i], wantLabels[i])
		}
	}

	if response.Columns == nil {
		t.Error("columns are an empty list and not none")
	}
}

func TestQueryIpChanges_TheFirstValueOfAnInterfaceWithNoEarlierOneIsNotAChange(t *testing.T) {
	repo := &trafficRepo{transitions: tracking.ResultOrError[tracking.Transitions]{Result: tracking.Transitions{
		Items: []tracking.Transition{{Time: minute(10), Value: "10.0.0.1"}, {Time: minute(200), Value: "10.0.0.2"}},
	}}}

	response, err := queryIpChanges(context.Background(), repo, ipRequest(), minute(1000))

	if err != nil || len(response.Times) != 1 || response.Labels[0] != "10.0.0.2" {
		t.Errorf("%v %+v", err, response)
	}
}

func TestQueryIpChanges_NoRepoNoChangesNoDataTooManyChangesOrAFailure(t *testing.T) {
	ctx := context.Background()

	if response, err := queryIpChanges(ctx, nil, ipRequest(), minute(1000)); err != nil || len(response.Times) != 0 {
		t.Errorf("no repo: %v %+v", err, response)
	}

	for name, result := range map[string]tracking.ResultOrError[tracking.Transitions]{
		"no changes": {Result: tracking.Transitions{Start: "10.0.0.1"}},
		"no data":    {Error: tracking.ErrNoData},
	} {
		if response, err := queryIpChanges(ctx, &trafficRepo{transitions: result}, ipRequest(), minute(1000)); err != nil || len(response.Times) != 0 {
			t.Errorf("%s: %v %+v", name, err, response)
		}
	}

	truncated := tracking.ResultOrError[tracking.Transitions]{Result: tracking.Transitions{Start: "a", Truncated: true, Items: []tracking.Transition{{Time: minute(1), Value: "b"}}}}

	if _, err := queryIpChanges(ctx, &trafficRepo{transitions: truncated}, ipRequest(), minute(1000)); !errors.Is(err, spi.ErrDataBadRequest) {
		t.Errorf("too many changes: %v", err)
	}

	boom := errors.New("boom")

	if _, err := queryIpChanges(ctx, &trafficRepo{transitions: tracking.ResultOrError[tracking.Transitions]{Error: boom}}, ipRequest(), minute(1000)); !errors.Is(err, boom) {
		t.Errorf("a failure is passed on: %v", err)
	}
}

func TestAddressLabel_IsTheAddressesWithACommaAndASpaceBetweenOrNoAddress(t *testing.T) {
	for in, want := range map[any]string{
		"10.0.0.1": "10.0.0.1", "10.0.0.1,10.0.0.2": "10.0.0.1, 10.0.0.2", " 10.0.0.1 , fd00::1 ": "10.0.0.1, fd00::1", "": "No address", nil: "No address",
	} {
		if got := addressLabel(in); got != want {
			t.Errorf("%v: got %q, want %q", in, got, want)
		}
	}
}
