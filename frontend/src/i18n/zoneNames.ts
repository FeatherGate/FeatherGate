import { language } from './core.ts'

// ICU versions disagree on which spelling is primary. These aliases only
// affect the displayed name, never the zone used for dates or requests.
const cityAliases: Record<string, string> = {
  Asmera: 'Asmara', Godthab: 'Nuuk', Katmandu: 'Kathmandu', Calcutta: 'Kolkata',
  Saigon: 'Ho_Chi_Minh', Kiev: 'Kyiv', Rangoon: 'Yangon', Macao: 'Macau',
  Ulan_Bator: 'Ulaanbaatar', Faeroe: 'Faroe', Ponape: 'Pohnpei', Truk: 'Chuuk',
  Ashkhabad: 'Ashgabat', Dacca: 'Dhaka', Thimbu: 'Thimphu', Chungking: 'Chongqing',
  Ujung_Pandang: 'Makassar', Fort_Wayne: 'Indianapolis', Knox_IN: 'Knox',
}

const enNames: Record<string, string> = {
  DumontDUrville: "Dumont d'Urville", St_Johns: "St. John's",
  Center: 'Center, North Dakota', Petersburg: 'Petersburg, Indiana',
  Faroe: 'Faroe Islands', Canary: 'Canary Islands', Christmas: 'Christmas Island',
  Easter: 'Easter Island', Lord_Howe: 'Lord Howe Island',
}

// Key by the final component so both the short and nested IANA names
// (e.g. America/Indianapolis and America/Indiana/Indianapolis) work.
const zhCities: Record<string, string> = {
  // Africa
  Abidjan: '阿比让', Accra: '阿克拉', Addis_Ababa: '亚的斯亚贝巴', Algiers: '阿尔及尔',
  Asmara: '阿斯马拉', Bamako: '巴马科', Bangui: '班吉', Banjul: '班珠尔',
  Bissau: '比绍', Blantyre: '布兰太尔', Brazzaville: '布拉柴维尔', Bujumbura: '布琼布拉',
  Cairo: '开罗', Casablanca: '卡萨布兰卡', Ceuta: '休达', Conakry: '科纳克里',
  Dakar: '达喀尔', Dar_es_Salaam: '达累斯萨拉姆', Djibouti: '吉布提', Douala: '杜阿拉',
  El_Aaiun: '阿尤恩', Freetown: '弗里敦', Gaborone: '哈博罗内', Harare: '哈拉雷',
  Johannesburg: '约翰内斯堡', Juba: '朱巴', Kampala: '坎帕拉', Khartoum: '喀土穆',
  Kigali: '基加利', Kinshasa: '金沙萨', Lagos: '拉各斯', Libreville: '利伯维尔',
  Lome: '洛美', Luanda: '罗安达', Lubumbashi: '卢本巴希', Lusaka: '卢萨卡',
  Malabo: '马拉博', Maputo: '马普托', Maseru: '马塞卢', Mbabane: '姆巴巴内',
  Mogadishu: '摩加迪沙', Monrovia: '蒙罗维亚', Nairobi: '内罗毕', Ndjamena: '恩贾梅纳',
  Niamey: '尼亚美', Nouakchott: '努瓦克肖特', Ouagadougou: '瓦加杜古', 'Porto-Novo': '波多诺伏',
  Sao_Tome: '圣多美', Tripoli: '的黎波里', Tunis: '突尼斯', Windhoek: '温得和克',

  // America
  Adak: '埃达克', Anchorage: '安克雷奇', Anguilla: '安圭拉', Antigua: '安提瓜',
  Araguaina: '阿拉瓜伊纳', Aruba: '阿鲁巴', Asuncion: '亚松森', Atikokan: '阿蒂科肯',
  Bahia: '巴伊亚', Bahia_Banderas: '班德拉斯湾', Barbados: '巴巴多斯', Belem: '贝伦',
  Belize: '伯利兹', Beulah: '比尤拉', 'Blanc-Sablon': '布朗萨布隆', Boa_Vista: '博阿维斯塔',
  Bogota: '波哥大', Boise: '博伊西', Buenos_Aires: '布宜诺斯艾利斯', Cambridge_Bay: '剑桥湾',
  Campo_Grande: '大坎普', Cancun: '坎昆', Caracas: '加拉加斯', Catamarca: '卡塔马卡',
  Cayenne: '卡宴', Cayman: '开曼群岛', Center: '北达科他州森特', Chicago: '芝加哥',
  Chihuahua: '奇瓦瓦', Ciudad_Juarez: '华雷斯城', Coral_Harbour: '科勒尔港', Cordoba: '科尔多瓦',
  Costa_Rica: '哥斯达黎加', Coyhaique: '科伊艾克', Creston: '克雷斯顿', Cuiaba: '库亚巴',
  Curacao: '库拉索', Danmarkshavn: '丹麦港', Dawson: '道森', Dawson_Creek: '道森克里克',
  Denver: '丹佛', Detroit: '底特律', Dominica: '多米尼克', Edmonton: '埃德蒙顿',
  Eirunepe: '埃鲁内佩', El_Salvador: '萨尔瓦多', Fort_Nelson: '纳尔逊堡', Fortaleza: '福塔莱萨',
  Glace_Bay: '格莱斯湾', Goose_Bay: '古斯湾', Grand_Turk: '大特克岛', Grenada: '格林纳达',
  Guadeloupe: '瓜德罗普', Guatemala: '危地马拉', Guayaquil: '瓜亚基尔', Guyana: '圭亚那',
  Halifax: '哈利法克斯', Havana: '哈瓦那', Hermosillo: '埃莫西约', Indianapolis: '印第安纳波利斯',
  Inuvik: '伊努维克', Iqaluit: '伊魁特', Jamaica: '牙买加', Jujuy: '胡胡伊',
  Juneau: '朱诺', Knox: '诺克斯', Kralendijk: '克拉伦代克', La_Paz: '拉巴斯',
  La_Rioja: '拉里奥哈', Lima: '利马', Los_Angeles: '洛杉矶', Louisville: '路易维尔',
  Lower_Princes: '下普林斯区', Maceio: '马塞约', Managua: '马那瓜', Manaus: '马瑙斯',
  Marengo: '马伦戈', Marigot: '马里戈', Martinique: '马提尼克', Matamoros: '马塔莫罗斯',
  Mazatlan: '马萨特兰', Mendoza: '门多萨', Menominee: '梅诺米尼', Merida: '梅里达',
  Metlakatla: '梅特拉卡特拉', Mexico_City: '墨西哥城', Miquelon: '密克隆岛', Moncton: '蒙克顿',
  Monterrey: '蒙特雷', Montevideo: '蒙得维的亚', Monticello: '蒙蒂塞洛', Montserrat: '蒙特塞拉特',
  Nassau: '拿骚', New_Salem: '新塞勒姆', New_York: '纽约', Nome: '诺姆',
  Noronha: '费尔南多迪诺罗尼亚群岛', Nuuk: '努克', Ojinaga: '奥希纳加', Panama: '巴拿马',
  Paramaribo: '帕拉马里博', Petersburg: '印第安纳州彼得斯堡', Phoenix: '菲尼克斯',
  'Port-au-Prince': '太子港', Port_of_Spain: '西班牙港', Porto_Velho: '韦柳港', Puerto_Rico: '波多黎各',
  Punta_Arenas: '蓬塔阿雷纳斯', Rankin_Inlet: '兰金因莱特', Recife: '累西腓', Regina: '里贾纳',
  Resolute: '雷索卢特', Rio_Branco: '里奥布兰科', Rio_Gallegos: '里奥加耶戈斯', Salta: '萨尔塔',
  San_Juan: '圣胡安', San_Luis: '圣路易斯', Santarem: '圣塔伦', Santiago: '圣地亚哥',
  Santo_Domingo: '圣多明各', Sao_Paulo: '圣保罗', Scoresbysund: '斯科斯比松', Sitka: '锡特卡',
  St_Barthelemy: '圣巴泰勒米', St_Johns: '圣约翰斯', St_Kitts: '圣基茨', St_Lucia: '圣卢西亚',
  St_Thomas: '圣托马斯岛', St_Vincent: '圣文森特', Swift_Current: '斯威夫特卡伦特',
  Tegucigalpa: '特古西加尔巴', Tell_City: '特尔城', Thule: '图勒', Tijuana: '蒂华纳',
  Toronto: '多伦多', Tortola: '托尔托拉岛', Tucuman: '图库曼', Ushuaia: '乌斯怀亚',
  Vancouver: '温哥华', Vevay: '维维', Vincennes: '文森斯', Whitehorse: '怀特霍斯',
  Winamac: '威纳马克', Winnipeg: '温尼伯', Yakutat: '亚库塔特',

  // Antarctica and Arctic
  Casey: '凯西站', Davis: '戴维斯站', DumontDUrville: '迪蒙迪维尔站', Macquarie: '麦夸里岛',
  Mawson: '莫森站', McMurdo: '麦克默多站', Palmer: '帕尔默站', Rothera: '罗瑟拉站',
  Syowa: '昭和站', Troll: '特罗尔站', Vostok: '东方站', Longyearbyen: '朗伊尔城',

  // Asia
  Aden: '亚丁', Almaty: '阿拉木图', Amman: '安曼', Anadyr: '阿纳德尔',
  Aqtau: '阿克套', Aqtobe: '阿克托别', Ashgabat: '阿什哈巴德', Atyrau: '阿特劳',
  Baghdad: '巴格达', Bahrain: '巴林', Baku: '巴库', Bangkok: '曼谷',
  Barnaul: '巴尔瑙尔', Beirut: '贝鲁特', Bishkek: '比什凯克', Brunei: '文莱',
  Chita: '赤塔', Colombo: '科伦坡', Damascus: '大马士革', Dhaka: '达卡',
  Dili: '帝力', Dubai: '迪拜', Dushanbe: '杜尚别', Famagusta: '法马古斯塔',
  Gaza: '加沙', Hebron: '希伯伦', Ho_Chi_Minh: '胡志明市', Hong_Kong: '香港',
  Hovd: '科布多', Irkutsk: '伊尔库茨克', Jakarta: '雅加达', Jayapura: '查亚普拉',
  Jerusalem: '耶路撒冷', Kabul: '喀布尔', Kamchatka: '堪察加', Karachi: '卡拉奇',
  Kathmandu: '加德满都', Khandyga: '汉德加', Kolkata: '加尔各答', Krasnoyarsk: '克拉斯诺亚尔斯克',
  Kuala_Lumpur: '吉隆坡', Kuching: '古晋', Kuwait: '科威特', Macau: '澳门',
  Magadan: '马加丹', Makassar: '望加锡', Manila: '马尼拉', Muscat: '马斯喀特',
  Nicosia: '尼科西亚', Novokuznetsk: '新库兹涅茨克', Novosibirsk: '新西伯利亚', Omsk: '鄂木斯克',
  Oral: '乌拉尔斯克', Phnom_Penh: '金边', Pontianak: '坤甸', Pyongyang: '平壤',
  Qatar: '卡塔尔', Qostanay: '科斯塔奈', Qyzylorda: '克孜勒奥尔达', Riyadh: '利雅得',
  Sakhalin: '萨哈林岛', Samarkand: '撒马尔罕', Seoul: '首尔', Shanghai: '上海',
  Singapore: '新加坡', Srednekolymsk: '中科雷姆斯克', Taipei: '台北', Tashkent: '塔什干',
  Tbilisi: '第比利斯', Tehran: '德黑兰', Thimphu: '廷布', Tokyo: '东京',
  Tomsk: '托木斯克', Ulaanbaatar: '乌兰巴托', Urumqi: '乌鲁木齐', 'Ust-Nera': '乌斯季涅拉',
  Vientiane: '万象', Vladivostok: '符拉迪沃斯托克', Yakutsk: '雅库茨克', Yangon: '仰光',
  Yekaterinburg: '叶卡捷琳堡', Yerevan: '埃里温',

  // Atlantic and Australia
  Azores: '亚速尔群岛', Bermuda: '百慕大', Canary: '加那利群岛', Cape_Verde: '佛得角',
  Faroe: '法罗群岛', Madeira: '马德拉群岛', Reykjavik: '雷克雅未克', South_Georgia: '南乔治亚岛',
  St_Helena: '圣赫勒拿岛', Stanley: '斯坦利',
  Adelaide: '阿德莱德', Brisbane: '布里斯班', Broken_Hill: '布罗肯希尔', Darwin: '达尔文',
  Eucla: '尤克拉', Hobart: '霍巴特', Lindeman: '林德曼岛', Lord_Howe: '豪勋爵岛',
  Melbourne: '墨尔本', Perth: '珀斯', Sydney: '悉尼',

  // Europe
  Amsterdam: '阿姆斯特丹', Andorra: '安道尔', Astrakhan: '阿斯特拉罕', Athens: '雅典',
  Belgrade: '贝尔格莱德', Berlin: '柏林', Bratislava: '布拉迪斯拉发', Brussels: '布鲁塞尔',
  Bucharest: '布加勒斯特', Budapest: '布达佩斯', Busingen: '比辛根', Chisinau: '基希讷乌',
  Copenhagen: '哥本哈根', Dublin: '都柏林', Gibraltar: '直布罗陀', Guernsey: '根西岛',
  Helsinki: '赫尔辛基', Isle_of_Man: '马恩岛', Istanbul: '伊斯坦布尔', Jersey: '泽西岛',
  Kaliningrad: '加里宁格勒', Kirov: '基洛夫', Kyiv: '基辅', Lisbon: '里斯本',
  Ljubljana: '卢布尔雅那', London: '伦敦', Luxembourg: '卢森堡', Madrid: '马德里',
  Malta: '马耳他', Mariehamn: '玛丽港', Minsk: '明斯克', Monaco: '摩纳哥',
  Moscow: '莫斯科', Oslo: '奥斯陆', Paris: '巴黎', Podgorica: '波德戈里察',
  Prague: '布拉格', Riga: '里加', Rome: '罗马', Samara: '萨马拉',
  San_Marino: '圣马力诺', Sarajevo: '萨拉热窝', Saratov: '萨拉托夫', Simferopol: '辛菲罗波尔',
  Skopje: '斯科普里', Sofia: '索非亚', Stockholm: '斯德哥尔摩', Tallinn: '塔林',
  Tirane: '地拉那', Ulyanovsk: '乌里扬诺夫斯克', Vaduz: '瓦杜兹', Vatican: '梵蒂冈',
  Vienna: '维也纳', Vilnius: '维尔纽斯', Volgograd: '伏尔加格勒', Warsaw: '华沙',
  Zagreb: '萨格勒布', Zurich: '苏黎世',

  // Indian and Pacific
  Antananarivo: '塔那那利佛', Chagos: '查戈斯群岛', Christmas: '圣诞岛', Cocos: '科科斯群岛',
  Comoro: '科摩罗', Kerguelen: '凯尔盖朗群岛', Mahe: '马埃岛', Maldives: '马尔代夫',
  Mauritius: '毛里求斯', Mayotte: '马约特岛', Reunion: '留尼汪岛',
  Apia: '阿皮亚', Auckland: '奥克兰', Bougainville: '布干维尔岛', Chatham: '查塔姆群岛',
  Chuuk: '楚克', Easter: '复活节岛', Efate: '埃法特岛', Enderbury: '恩德伯里岛',
  Fakaofo: '法考福', Fiji: '斐济', Funafuti: '富纳富提', Galapagos: '加拉帕戈斯群岛',
  Gambier: '甘比尔群岛', Guadalcanal: '瓜达尔卡纳尔岛', Guam: '关岛', Honolulu: '檀香山',
  Kanton: '坎顿岛', Kiritimati: '基里蒂马蒂岛', Kosrae: '科斯雷岛', Kwajalein: '夸贾林环礁',
  Majuro: '马朱罗', Marquesas: '马克萨斯群岛', Midway: '中途岛', Nauru: '瑙鲁',
  Niue: '纽埃', Norfolk: '诺福克岛', Noumea: '努美阿', Pago_Pago: '帕果帕果',
  Palau: '帕劳', Pitcairn: '皮特凯恩群岛', Pohnpei: '波纳佩岛', Port_Moresby: '莫尔兹比港',
  Rarotonga: '拉罗汤加岛', Saipan: '塞班岛', Tahiti: '塔希提岛', Tarawa: '塔拉瓦',
  Tongatapu: '汤加塔布岛', Wake: '威克岛', Wallis: '瓦利斯岛',

  // Additional places listed by older versions of ICU.
  Choibalsan: '乔巴山', Chongqing: '重庆', Harbin: '哈尔滨', Kashgar: '喀什',
  Montreal: '蒙特利尔', Nipigon: '尼皮贡', Pangnirtung: '庞尼唐', Rainy_River: '雷尼里弗',
  Santa_Isabel: '圣伊萨贝尔', Thunder_Bay: '桑德贝', Yellowknife: '耶洛奈夫',
  Uzhgorod: '乌日霍罗德', Zaporozhye: '扎波罗热', Currie: '柯里', South_Pole: '南极点',
  Johnston: '约翰斯顿环礁', Yap: '雅浦岛', Timbuktu: '廷巴克图',
  Tiraspol: '蒂拉斯波尔', Ensenada: '恩塞纳达', Jan_Mayen: '扬马延岛', Shiprock: '希普罗克',
}

function cityName(zone: string) {
  const last = zone.split('/').at(-1) || zone
  const city = Object.hasOwn(cityAliases, last) ? cityAliases[last] : last
  if (!Object.hasOwn(zhCities, city)) return
  if (language.value === 'zh-CN') return zhCities[city]
  return Object.hasOwn(enNames, city) ? enNames[city] : city.replaceAll('_', ' ')
}

export function zoneName(zone: string): string {
  if (/^[+-]/.test(zone)) return 'UTC' + zone
  if (zone === 'UTC') return zone
  // The sign in an Etc/GMT name is inverted by the IANA convention.
  const fixed = /^Etc\/GMT([+-])(\d+)$/.exec(zone)
  if (fixed) return fixed[2] === '0' ? 'UTC' : 'UTC' + (fixed[1] === '+' ? '-' : '+') + fixed[2]
  const name = cityName(zone)
  if (name) return name

  // Resolve non-geographic aliases such as US/Eastern. A newer browser may
  // also know a zone added after this city list was published.
  try {
    const format = new Intl.DateTimeFormat('zh-CN', { timeZone: zone, timeZoneName: 'longGeneric' })
    const canonical = format.resolvedOptions().timeZone
    if (canonical === 'UTC') return canonical
    const resolved = cityName(canonical)
    if (resolved) return resolved
    if (language.value === 'zh-CN') {
      const label = format.formatToParts().find(part => part.type === 'timeZoneName')?.value
      if (label && /\p{Script=Han}/u.test(label) && !/[A-Za-z]/.test(label)) return label
    }
  } catch { /* Unsupported by this runtime. */ }
  return language.value === 'zh-CN' ? '其他时区' : (zone.split('/').at(-1) || zone).replaceAll('_', ' ')
}
