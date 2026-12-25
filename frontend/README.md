# GIKI Transport System - Frontend

Bus booking platform for university transport. Built with React, TypeScript, and Tailwind CSS.

## Setup

```bash
npm install
npm run dev
```

Opens at `http://localhost:5173`

## Build

```bash
npm run build
npm run preview
```

## Pages

| Route | Description |
|-------|-------------|
| `/` | Booking page - select city, time, stop, and book tickets |

## Environment

Create `.env` file:

```
VITE_API_URL=http://localhost:8000/api
# Cloudflare Turnstile (public site key — see root .env.example for test keys)
VITE_TURNSTILE_SITE_KEY=1x00000000000000000000AA
```

## Scripts

| Command | Description |
|---------|-------------|
| `npm run dev` | Start development server |
| `npm run build` | Build for production |
| `npm run preview` | Preview production build |
| `npm run lint` | Run ESLint |
