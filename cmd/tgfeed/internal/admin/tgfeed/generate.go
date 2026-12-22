// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package tgfeed

//go:generate go tool plug generate -o tgfeed_plug.go schema.plug
//go:generate go tool plug generate -http-client -o ../tgfeedhttp/client.go schema.plug
//go:generate go tool addcopyright
