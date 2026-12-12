/*
   Copyright (C) 2026  X140J

   This program is free software: you can redistribute it and/or modify
   it under the terms of the GNU Affero General Public License as published by
   the Free Software Foundation, either version 3 of the License, or
   (at your option) any later version.
*/

package JettyNat

// exitTunMarker is carried in the existing TUN setup request until the public
// protobuf API grows a dedicated exit-gateway RPC. It is deliberately scoped
// to the occupied-CIDR list, which is otherwise only advisory metadata.
const exitTunMarker = "gullix-exit-ipv4-v1"

func isExitTunRequest(values []string) bool {
	for _, value := range values {
		if value == exitTunMarker {
			return true
		}
	}
	return false
}
