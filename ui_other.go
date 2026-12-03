//go:build !windows

package main

func runUI(url string, noBrowser, browserMode bool) {
	if !noBrowser {
		openBrowser(url)
	}
	select {}
}
