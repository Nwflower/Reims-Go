package app

const qqGroupShortURL = "https://qm.qq.com/q/TBmRJlVbSo"

// CanOpenQQGroup reports whether the window can open the invitation in a browser.
func (a *App) CanOpenQQGroup() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ctx != nil
}

// OpenQQGroup opens the community invitation in the default browser.
func (a *App) OpenQQGroup() error {
	return a.OpenURL(qqGroupShortURL)
}
