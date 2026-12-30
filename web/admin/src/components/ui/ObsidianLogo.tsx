interface ObsidianLogoProps {
  size?: 24 | 40 | 56;
  className?: string;
}

const RADIUS_BY_SIZE: Record<24 | 40 | 56, number> = {
  24: 6,
  40: 10,
  56: 14,
};

/**
 * Static Obsidian 4-leaf twin-eye emblem aligned with Fairy desktop & iOS branding.
 */
export function ObsidianLogo({ size = 56, className = '' }: ObsidianLogoProps) {
  const radius = RADIUS_BY_SIZE[size];
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 56 56"
      fill="none"
      xmlns="http://www.w3.org/2000/svg"
      aria-hidden="true"
      className={className}
      style={{ borderRadius: `${radius}px` }}
    >
      <rect width="56" height="56" rx="14" fill="#171717" />
      <rect
        x="0.5"
        y="0.5"
        width="55"
        height="55"
        rx="13.5"
        stroke="rgba(255,255,255,0.12)"
      />
      <path
        d="M28 11.5C31.9 11.5 35 14.7 35 18.7C35 20.1 34.6 21.4 33.9 22.5C35 21.8 36.3 21.4 37.7 21.4C41.7 21.4 44.9 24.5 44.9 28.4C44.9 32.3 41.7 35.4 37.7 35.4C36.3 35.4 35 35 33.9 34.3C34.6 35.4 35 36.7 35 38.1C35 42.1 31.9 45.3 28 45.3C24.1 45.3 21 42.1 21 38.1C21 36.7 21.4 35.4 22.1 34.3C21 35 19.7 35.4 18.3 35.4C14.3 35.4 11.1 32.3 11.1 28.4C11.1 24.5 14.3 21.4 18.3 21.4C19.7 21.4 21 21.8 22.1 22.5C21.4 21.4 21 20.1 21 18.7C21 14.7 24.1 11.5 28 11.5Z"
        fill="#262629"
        stroke="rgba(255,255,255,0.08)"
        strokeWidth="0.75"
      />
      <ellipse cx="23.4" cy="28.2" rx="2.3" ry="3.4" fill="#F2F2F2" />
      <ellipse cx="32.6" cy="28.2" rx="2.3" ry="3.4" fill="#F2F2F2" />
    </svg>
  );
}
