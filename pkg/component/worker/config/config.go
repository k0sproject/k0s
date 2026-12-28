// SPDX-FileCopyrightText: 2022 k0s authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/k0sproject/k0s/internal/pkg/net"
	"github.com/k0sproject/k0s/pkg/apis/k0s/v1beta1"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	kubeletv1beta1 "k8s.io/kubelet/config/v1beta1"

	"sigs.k8s.io/yaml"
)

type Profile struct {
	APIServerAddresses      []net.HostPort
	KubeletConfiguration    kubeletv1beta1.KubeletConfiguration
	NodeLocalLoadBalancing  *v1beta1.NodeLocalLoadBalancing
	Konnectivity            Konnectivity
	PauseImage              *v1beta1.ImageSpec
	DualStackEnabled        bool
	AutopilotDisabled       bool
	K0sCloudProviderEnabled bool
	PrimaryAddressFamily    v1beta1.PrimaryAddressFamilyType
}

func (p *Profile) DeepCopy() *Profile {
	if p == nil {
		return nil
	}
	out := new(Profile)
	p.DeepCopyInto(out)
	return out
}

func (p *Profile) DeepCopyInto(out *Profile) {
	*out = *p

	if p.APIServerAddresses != nil {
		out.APIServerAddresses = slices.Clone(p.APIServerAddresses)
	}
	p.KubeletConfiguration.DeepCopyInto(&out.KubeletConfiguration)
	if p.NodeLocalLoadBalancing != nil {
		in, out := &p.NodeLocalLoadBalancing, &out.NodeLocalLoadBalancing
		*out = new(v1beta1.NodeLocalLoadBalancing)
		(*in).DeepCopyInto(*out)
	}
}

func (p *Profile) Validate(path *field.Path) (errs field.ErrorList) {
	if p == nil {
		return
	}

	errs = append(errs, p.NodeLocalLoadBalancing.Validate(path.Child("nodeLocalLoadBalancing"))...)
	errs = append(errs, p.Konnectivity.Validate(path.Child("konnectivity"))...)

	return
}

type Konnectivity struct {
	Enabled   bool   `json:"enabled,omitempty"`
	AgentPort uint16 `json:"agentPort,omitempty"`
}

func (k *Konnectivity) Validate(path *field.Path) (errs field.ErrorList) {
	if k == nil {
		return
	}

	agentPort := int(k.AgentPort)
	for _, msg := range validation.IsValidPortNum(agentPort) {
		errs = append(errs, field.Invalid(path.Child("agentPort"), agentPort, msg))
	}

	return
}

func FromConfigMapData(data map[string]string) (*Profile, error) {
	var config Profile
	var errs []error
	forEachConfigMapEntry(&config, func(fieldName string, ptr any) {
		data, ok := data[fieldName]
		if ok {
			if err := yaml.Unmarshal([]byte(data), ptr); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", fieldName, err))
			}
		}
	})

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	if errs := config.Validate(nil); len(errs) > 0 {
		return nil, errs.ToAggregate()
	}

	return &config, nil
}

func ToConfigMapData(profile *Profile) (map[string]string, error) {
	if profile == nil {
		return nil, errors.New("cannot marshal nil profile")
	}
	if errs := profile.Validate(nil); len(errs) > 0 {
		return nil, errs.ToAggregate()
	}

	data := make(map[string]string)

	var errs []error
	forEachConfigMapEntry(profile, func(fieldName string, ptr any) {
		if reflect.ValueOf(ptr).Elem().IsZero() {
			return
		}
		bytes, err := json.Marshal(ptr)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", fieldName, err))
			return
		}

		data[fieldName] = string(bytes)
	})

	if err := errors.Join(errs...); err != nil {
		return nil, err
	}

	return data, nil
}

func forEachConfigMapEntry(profile *Profile, f func(fieldName string, ptr any)) {
	for fieldName, ptr := range map[string]any{
		"apiServerAddresses":      &profile.APIServerAddresses,
		"kubeletConfiguration":    &profile.KubeletConfiguration,
		"nodeLocalLoadBalancing":  &profile.NodeLocalLoadBalancing,
		"konnectivity":            &profile.Konnectivity,
		"pauseImage":              &profile.PauseImage,
		"dualStackEnabled":        &profile.DualStackEnabled,
		"autopilotDisabled":       &profile.AutopilotDisabled,
		"k0sCloudProviderEnabled": &profile.K0sCloudProviderEnabled,
		"primaryAddressFamily":    &profile.PrimaryAddressFamily,
	} {
		f(fieldName, ptr)
	}
}
