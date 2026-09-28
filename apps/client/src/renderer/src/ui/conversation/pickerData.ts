// Emoji offered by the picker, in the order they are shown: the everyday ones
// first so the common cases are one tap from the top, then themed runs that a
// user scrolls to deliberately.
//
// Two constraints shape the list. Every entry must be usable as a reaction, not
// just as message text, because the same strings back the reaction bar. And
// every entry must stay inside the server's 16-rune cap (maxEmojiLen in
// internal/messages) — which rules out the long ZWJ sequences (family and
// profession emoji) that are well past it and that platforms also render
// inconsistently, so a reaction would either be refused or look unlike the
// button that sent it.
//
// The grid is a fixed 8 columns in a scrolling box, so length costs a scroll and
// not layout.
export const PICKER_EMOJI = [
  // The first two rows are the ones a user reaches for constantly, and they are
  // the only ones visible without scrolling — so they are ordered by how often
  // they get sent rather than grouped by theme. Everything after them is a
  // themed run to scroll to on purpose.
  "😂", "😭", "😍", "🥰", "🥳", "😎", "😁", "🤣",
  "😊", "😘", "😇", "🤩", "🤗", "😀", "🙂", "🤔",
  // The rest of the faces and feelings.
  "🤯", "🫠", "🫡", "🤫", "🤥", "🥲", "😌", "😴",
  "😢", "😤", "😡", "🤠", "😈", "💀", "🤡", "👻",
  // Gestures and people.
  "👍", "👎", "👌", "✌️", "🤞", "🤟", "🤘", "👊",
  "✊", "🤛", "🤜", "👏", "🙌", "👐", "🤲", "🙏",
  "💪", "👋", "🤝", "🫶", "👀", "🧠", "👶", "🧑‍💻",
  // Hearts and symbols of affection.
  "❤️", "🧡", "💛", "💚", "💙", "💜", "🖤", "🤍",
  "🤎", "💔", "❣️", "💕", "💞", "💓", "💗", "💖",
  // Hands and approval.
  "✅", "❌", "❗", "❓", "⚠️", "🚫", "🔞", "♻️",
  // Celebration and emphasis. 👏 is the applause gesture and appears once, with
  // the other gestures above.
  "🎉", "🎊", "🔥", "✨", "💯", "⭐", "🌟", "💫",
  "🎈", "🎁", "🏆", "🥇", "🎯", "🎵", "🎶", "💃",
  // Nature and weather.
  "🌈", "☀️", "🌤️", "⛅", "🌧️", "⛈️", "❄️", "☃️",
  "🌊", "🍀", "🌸", "🌺", "🌻", "🌹", "🌷", "🌿",
  "🍂", "🌙", "🌍", "🌎", "🌏", "🌞", "🪐", "☄️",
  // Animals.
  "🐶", "🐱", "🐭", "🐹", "🐰", "🦊", "🐻", "🐼",
  "🐨", "🐯", "🦁", "🐮", "🐷", "🐸", "🐵", "🐔",
  "🐧", "🐦", "🦆", "🦉", "🦇", "🐺", "🐗", "🐴",
  "🦄", "🐝", "🦋", "🐌", "🐞", "🐢", "🐙", "🦀",
  "🐠", "🐟", "🐬", "🐳", "🦈", "🌵", "🌲", "🌴",
  // Food and drink.
  "🍏", "🍎", "🍐", "🍊", "🍋", "🍌", "🍉", "🍇",
  "🍓", "🫐", "🍈", "🍒", "🍑", "🥭", "🍍", "🥥",
  "🥝", "🍅", "🥑", "🥦", "🥕", "🌽", "🌶️", "🥔",
  "🍞", "🥐", "🧀", "🍳", "🥓", "🍔", "🍟", "🍕",
  "🌭", "🌮", "🌯", "🥗", "🍝", "🍜", "🍲", "🍣",
  "🍰", "🎂", "🍪", "🍩", "🍫", "🍬", "☕", "🍵",
  "🧋", "🥤", "🍺", "🍻", "🥂", "🍷", "🍸", "🧃",
  // Activity and travel.
  "⚽", "🏀", "🏈", "⚾", "🎾", "🏐", "🏉", "🎱",
  "🏓", "🏸", "🥅", "⛳", "🏹", "🎣", "🥊", "🛹",
  "🚴", "🏃", "🧗", "🏊", "🤸", "🧘", "🎿", "⛷️",
  "🏂", "🏋️", "🚗", "🚕", "🚌", "🚎", "🏎️", "🚓",
  "🚑", "🚒", "✈️", "🚀", "🛸", "🚁", "⛵", "🚢",
  "🚂", "🗺️", "🏔️", "🏕️", "🏖️", "🏝️", "🗼", "🗽",
  // Objects and work.
  "⌚", "📱", "💻", "⌨️", "🖥️", "🖨️", "🖲️", "💾",
  "💿", "📷", "📹", "🎥", "📞", "☎️", "📺", "📻",
  "⏰", "⌛", "🔋", "🔌", "💡", "🔦", "📔", "📚",
  "📝", "✏️", "📌", "📎", "✂️", "🔑", "🔒", "🔓",
  "🛠️", "⚙️", "🧰", "🧲", "⚖️", "🔧", "🔨", "🧪",
  "💊", "💉", "🩺", "🧬", "🔬", "🔭", "📡", "🕯️",
]

// Bundled client-side sticker artworks (simple PNGs; served via the upload
// pipeline so they behave like any photo attachment). Emoji is the sticker the
// artwork depicts.
export const STICKERS: { src: string; emoji: string }[] = [
  { src: new URL("../../assets/stickers/heart.png", import.meta.url).toString(), emoji: "❤️" },
  { src: new URL("../../assets/stickers/star.png", import.meta.url).toString(), emoji: "⭐" },
  { src: new URL("../../assets/stickers/bolt.png", import.meta.url).toString(), emoji: "⚡" },
  { src: new URL("../../assets/stickers/smile.png", import.meta.url).toString(), emoji: "😀" },
]
