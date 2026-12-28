package netmon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/avanha/pmaas-spi"
	"github.com/avanha/pmaas-spi/datasource"
	"github.com/avanha/pmaas-spi/timeline"
	"github.com/avanha/pmaas-spi/tracking"
)

// addressField is the stored field that holds all the addresses of an interface.
const addressField = "IpAddresses"

func (p *plugin) ipChangesDataSource(entityId string, request spi.DataRequest) <-chan spi.DataResult {
	return p.startInterfaceQuery(entityId, request, func(ctx context.Context, repo tracking.TrackableHistoryRepo, _ time.Duration) (spi.DataResponse, error) {
		return queryIpChanges(ctx, repo, request, time.Now())
	})
}

// queryIpChanges is a row for each time the addresses of the interface changed in the range, at the time of the change, with the new
// addresses as its label. The addresses that it had when the range began are not a change, and so are not in it. An interface that has
// no address after a change is labeled so.
func queryIpChanges(
	ctx context.Context, repo tracking.TrackableHistoryRepo, request spi.DataRequest, now time.Time) (spi.DataResponse, error) {
	if repo == nil {
		return spi.DataResponse{}, nil
	}

	end := request.To

	if end.IsZero() || end.After(now) {
		end = now
	}

	result := repo.Transitions(ctx, tracking.TransitionsQuery{
		From: request.From, To: end, Field: addressField, Limit: timeline.DefaultMaxChanges})

	if err := timeline.QueryError(result.Error); err != nil || result.Result.Truncated || len(result.Result.Items) == 0 {
		if err == nil && result.Result.Truncated {
			err = fmt.Errorf("%w: the range has too many address changes", spi.ErrDataBadRequest)
		}

		return spi.DataResponse{}, err
	}

	response := spi.DataResponse{Columns: []spi.DataColumn{}}
	items := result.Result.Items

	// With no value known at the start of the range, the first one is the first there is, and is not a change.
	if result.Result.Start == nil {
		items = items[1:]
	}

	for _, item := range items {
		if item.Time.Before(request.From) || item.Time.After(end) {
			continue
		}

		response.Times = append(response.Times, datasource.EpochSeconds(item.Time))
		response.Labels = append(response.Labels, addressLabel(item.Value))
	}

	if len(response.Times) == 0 {
		return spi.DataResponse{}, nil
	}

	return response, nil
}

// addressLabel is the addresses of a change as a person reads them: a list with a comma and a space between, or "No address".
func addressLabel(value any) string {
	text, _ := value.(string)
	text = strings.TrimSpace(text)

	if text == "" {
		return "No address"
	}

	parts := strings.Split(text, ",")

	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}

	return strings.Join(parts, ", ")
}
