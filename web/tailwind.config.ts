import type { Config } from "tailwindcss";

// The dashboard shares threadify.dev's cartoon look (web-services/homepage):
// ink outlines on cream paper, pitch green actions, hard offset shadows,
// Lilita One headings, Nunito text and Space Mono code.
const ink = "#1B1B2F";

// Warm neutrals running from cream paper to ink. gray and stone share them so
// older and newer pages land on one palette without touching their classes.
const neutral = {
  50: "#FFFBF3",
  100: "#FBF1DF",
  200: "#F0E4CC",
  300: "#DED0B3",
  400: "#827E96",
  500: "#62607A",
  600: "#4A4A63",
  700: "#3A3A55",
  800: "#2A2A43",
  900: ink,
  950: "#111120",
};

// The homepage's pitch green, used wherever the app said emerald or green.
const pitch = {
  50: "#EEFAF2",
  100: "#D7F3E0",
  200: "#A9E6BE",
  300: "#7DD69C",
  400: "#5CC683",
  500: "#4CB872",
  600: "#3A9A5E",
  700: "#2E7D4F",
  800: "#24603D",
  900: "#1B4A2F",
  950: "#0E2A1A",
};

const hard = (size: number) => `${size}px ${size}px 0 0 ${ink}`;

export default {
  content: ["./index.html", "./app/**/{**,.client,.server}/**/*.{js,jsx,ts,tsx}"],
  theme: {
    extend: {
      colors: {
        background: "#FFF6E5",
        foreground: ink,
        primary: ink,
        secondary: "#FFFFFF",
        muted: neutral[100],
        border: neutral[200],
        black: ink,
        gray: neutral,
        stone: neutral,
        emerald: pitch,
        green: pitch,
        ink,
        cream: "#FFF6E5",
        pitch: { ...pitch, DEFAULT: "#4CB872", light: "#6CCB8C", dark: "#2E7D4F" },
        sun: { DEFAULT: "#FFC83D", light: "#FFE7A3" },
        coral: { DEFAULT: "#FF6B6B", light: "#FF8F8F" },
        cloud: { DEFAULT: "#7DB7FF", light: "#DCEBFF", dark: "#5B9BFF" },
        grape: "#C9B6FF",
        peach: "#FFB38A",
        mint: "#9BE7B4",
      },
      fontFamily: {
        sans: ['"Nunito Variable"', "Nunito", "system-ui", "-apple-system", '"Segoe UI"', "sans-serif"],
        display: ['"Lilita One"', '"Nunito Variable"', "system-ui", "sans-serif"],
        mono: ['"Space Mono"', "ui-monospace", "SFMono-Regular", "Menlo", "monospace"],
      },
      // One notch heavier than Tailwind's defaults: Nunito reads chunky, like the homepage.
      fontWeight: {
        normal: "500",
        medium: "600",
        semibold: "700",
        bold: "800",
        extrabold: "900",
        black: "900",
      },
      borderRadius: {
        DEFAULT: "0.375rem",
        md: "0.625rem",
        lg: "0.75rem",
        xl: "1rem",
        "2xl": "1.375rem",
        "3xl": "1.75rem",
      },
      boxShadow: {
        sm: hard(2),
        DEFAULT: hard(3),
        md: hard(4),
        lg: hard(5),
        xl: hard(6),
        "2xl": hard(8),
      },
      keyframes: {
        'slide-in-right': {
          '0%': { transform: 'translateX(100%)' },
          '100%': { transform: 'translateX(0)' },
        },
        bob: {
          '0%, 100%': { transform: 'translateY(0)' },
          '50%': { transform: 'translateY(-6px)' },
        },
        wiggle: {
          '0%, 100%': { transform: 'rotate(0)' },
          '25%': { transform: 'rotate(-10deg)' },
          '75%': { transform: 'rotate(10deg)' },
        },
      },
      animation: {
        'slide-in-right': 'slide-in-right 0.3s ease-out',
        bob: 'bob 2.6s ease-in-out infinite',
        wiggle: 'wiggle 0.6s ease-in-out',
      },
    },
  },
  plugins: [],
} satisfies Config;
