import { createApp } from 'vue';
import App from './App.vue';
import './style.css';

// Without a configured origin, the API is on the origin that serves this application.
const apiBaseUrl = import.meta.env.MANAGEMENT_API_BASE_URL ?? '';

createApp(App, { apiBaseUrl }).mount('#app');
