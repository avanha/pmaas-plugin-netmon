package entities

import (
	"reflect"

	"github.com/avanha/pmaas-spi/tracking"
)

type NetworkInterface interface {
	tracking.HistoryAwareTrackable
}

var NetworkInterfaceType = reflect.TypeOf((*NetworkInterface)(nil)).Elem()
