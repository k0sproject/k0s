// SPDX-FileCopyrightText: 2025 k0s authors
// SPDX-License-Identifier: Apache-2.0

package iface

import (
	"fmt"
	"iter"
	"net"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
)

func interfaceAddrs(i net.Interface) (iter.Seq[*net.IPNet], error) {
	link, err := netlink.LinkByName(i.Name)
	if err != nil {
		return nil, fmt.Errorf("failed to get link by name: %w", err)
	}

	addresses, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return nil, fmt.Errorf("failed to list IP addresses: %w", err)
	}

	return func(yield func(*net.IPNet) bool) {
		for _, a := range addresses {
			// skip secondary addresses. This is to avoid returning VIPs as the public address
			// https://github.com/k0sproject/k0s/issues/4664
			if a.Flags&unix.IFA_F_SECONDARY != 0 {
				continue
			}
			// skip deprecated addresses, such as the VIPs that CPLB adds to lo in BGP mode
			if a.Flags&unix.IFA_F_DEPRECATED != 0 {
				continue
			}
			// skip addresses with ongoing or failed DAD
			if a.Flags&(unix.IFA_F_TENTATIVE|unix.IFA_F_DADFAILED) != 0 {
				continue
			}
			// skip temporary (privacy) addresses, they rotate and are only meant for outgoing connections
			if a.Flags&unix.IFA_F_TEMPORARY != 0 {
				continue
			}

			if a.IPNet != nil {
				if !yield(a.IPNet) {
					return
				}
			}
		}
	}, nil
}
