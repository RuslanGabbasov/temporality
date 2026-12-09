import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import '@carbon/styles/css/styles.css'
import App from './App'
import './carbon.scss'
// Общие стили Presentation Engine (@temporality/ui-core) — после carbon.scss,
// чтобы каскад совпадал с прежним порядком блока presentation-* в нём.
import '@temporality/ui-core/presentation/presentation.css'

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
)