// Messages sent from the script inside a snapshot frame to the review screen.

export type AgentMessage =
  | { type: "height"; height: number }
  | { type: "open-link"; url: string };
