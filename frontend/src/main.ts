import { createApp } from 'vue'
import App from './App.vue'
// Later style sheets override earlier ones, so keep this order.
import './styles/base.css'
import './styles/playground.css'
import './styles/pages.css'
import './styles/pricing.css'
import './styles/theme.css'
import './styles/usage.css'
import './styles/preferences.css'
import './styles/settings.css'
import './styles/forms.css'

createApp(App).mount('#app')
