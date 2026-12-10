package planner

import (
	"fmt"
	"sort"
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

func sourceResourceNames(t core.Task) []string {
	names := append([]string(nil), t.RequiredResources...)
	names = append(names, t.RequestedResources...)
	for _, scoped := range t.RoleResources {
		names = append(names, scoped...)
	}
	for _, scoped := range t.AdmissionResources {
		names = append(names, scoped...)
	}
	for _, scoped := range t.StepResources {
		names = append(names, scoped...)
	}
	if t.WaitGate != nil && t.WaitGate.Kind == "resource" && t.WaitGate.Operation {
		names = append(names, t.WaitGate.Value)
	}
	return names
}

func withResourceCatalog(options Options, inputs map[string]core.Snapshot) (Options, map[string]string, error) {
	explicit := options.Resources != nil
	options.Resources = append([]Resource(nil), options.Resources...)
	lookup := map[string]string{}
	for _, resource := range options.Resources {
		for _, name := range append([]string{resource.Name}, resource.Aliases...) {
			lookup[strings.ToLower(name)] = resource.Name
		}
	}
	products := make([]string, 0, len(inputs))
	for product := range inputs {
		products = append(products, product)
	}
	sort.Strings(products)
	observedCapacity, unavailable := map[string]int{}, map[string]string{}
	for _, product := range products {
		snapshot := inputs[product]
		names := make([]string, 0, len(snapshot.Resources))
		for name := range snapshot.Resources {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			key := strings.ToLower(name)
			canonical, overridden := lookup[key]
			count := core.ResourceCapacity(snapshot, name)
			if !overridden {
				canonical = name
				options.Resources = append(options.Resources, Resource{Name: name, Capacity: count})
				observedCapacity[key] = count
				lookup[key] = name
			} else if other, native := observedCapacity[key]; native && other != count {
				return options, nil, fmt.Errorf("resource %q has conflicting store capacity; specify the shared planning capacity", name)
			}
			if reason := core.ResourceAvailability(snapshot, name, options.AsOf); reason != "" {
				if previous := unavailable[canonical]; previous != "" {
					unavailable[canonical] = previous + " / " + product + ": " + reason
				} else {
					unavailable[canonical] = product + ": " + reason
				}
			}
		}
	}
	if !explicit {
		// Old stores model undeclared named resources as one exclusive slot.
		legacy := map[string]string{}
		for _, snapshot := range inputs {
			for _, task := range snapshot.Tasks {
				for _, name := range sourceResourceNames(task) {
					key := strings.ToLower(name)
					if lookup[key] == "" && (legacy[key] == "" || name < legacy[key]) {
						legacy[key] = name
					}
				}
			}
		}
		for _, name := range legacy {
			options.Resources = append(options.Resources, Resource{Name: name, Capacity: 1})
		}
	}
	return options, unavailable, nil
}
