// Applies the theme from the config on top of global.css.

const tokenStyle = document.createElement('style')
const customStyle = document.createElement('style')

function setTokens(rule, tokens = {}) {
  // setProperty instead of building CSS text: a broken value can't affect other tokens
  for (const [name, value] of Object.entries(tokens)) rule.style.setProperty(`--${name}`, value)
}

export function applyTheme(theme = {}) {
  // These win from the app's own styles, which are in a cascade layer (see vite.config.js)
  document.head.append(tokenStyle, customStyle)

  tokenStyle.textContent = ':root:not(.dark) {} :root.dark {}'
  const [light, dark] = tokenStyle.sheet.cssRules
  setTokens(light, theme.light)
  setTokens(dark, theme.dark)

  customStyle.textContent = theme.custom_css ?? ''
  document.title = theme.title || 'Pi Dashboard'
}
