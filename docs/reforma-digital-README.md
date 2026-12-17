# embalses-cli

[embalses-cli](https://github.com/AbrahamCete/embalses-cli), de AbrahamCete (MIT): consulta de la
reserva hídrica actual e histórica de los embalses de España desde la terminal a partir del Boletín
Hidrológico Nacional del MITECO, con salida JSON y códigos de salida estables. Incluye resumen
nacional o por cuenca (`summary`), las 16 cuencas hidrográficas (`basins`), filtrado y ordenación de
los 375 embalses (`list`), ficha detallada con energía hidroeléctrica en GWh cuando aplica (`show`),
serie histórica semanal desde 1988 (`history`), comparativa con la misma semana de años anteriores
(`compare`) y servidor MCP (`mcp`). Es un binario de Go sin dependencias externas para Linux, macOS
y Windows; para usarlo en local, sigue su README.

No necesita cuenta ni clave de API y no guarda sesiones, cookies ni ficheros en la máquina. Solo
lee: ninguna orden modifica nada. Tampoco instala servicios en segundo plano ni abre navegadores,
bloquea redirecciones cross-origin o downgrade HTTPS→HTTP, y nunca intenta saltarse CAPTCHAs ni
protecciones anti-bot.

`embalses mcp` sirve un servidor MCP por stdio con seis herramientas de solo lectura
(`readOnlyHint: true`, `destructiveHint: false`): `embalses_summary`, `embalses_list_basins`,
`embalses_list_reservoirs`, `embalses_show_reservoir`, `embalses_reservoir_history` y
`embalses_compare_years`. Un agente lo arranca en local con
`{"command": "embalses", "args": ["mcp"]}`.

## Límites y fuente de datos

- Usa los servicios públicos ArcGIS REST del Boletín Hidrológico del MITECO (`Embalses_Mapa` y
  `Embalses_Total` en `https://services-eu1.arcgis.com/RvnYk1PBUJ9rrAuT/arcgis/rest/services`).
  `EMBALSES_BASE_URL` está restringido a hosts loopback (`localhost`, `127.0.0.1`, `::1`) sin
  credenciales, únicamente para pruebas locales.
- Los datos se actualizan semanalmente según la publicación oficial del boletín del MITECO; todas las
  fechas se muestran en UTC (`YYYY-MM-DD`) y los volúmenes en hm³ (energía hidroeléctrica en GWh).
- `Embalses_Total` contiene en ocasiones filas duplicadas para el mismo `(EMBALSE_ID, fecha)`: la
  CLI fusiona duplicados idénticos (exponiendo `duplicates_merged`) y devuelve error explícito
  (código `1`) si dos filas de la misma semana contradicen el volumen.
- Nunca fabrica ceros ante campos nulos: omite los campos de energía en embalses consuntivos y trata
  como error técnico (`upstream_error`, código `1`) cualquier `{"error": ...}` de ArcGIS con HTTP
  200.
- Ante errores transitorios `5xx`/red reintenta como máximo una vez respetando `Retry-After` en 503
  cuando cabe en el presupuesto; ante `403` o `429` clasifica en cabeceras y se detiene sin
  reintentar.
- Los datos proceden del Ministerio para la Transición Ecológica y el Reto Demográfico (MITECO).

## Solapes

No hay otro servidor de embalses ni de reserva hídrica en `packages/`.

## Al mover `upstream/`

`upstream/` tiene embalses-cli en el último commit revisado. Lo que instala cada persona lo decide
su README, así que fusionar una PR que mueve `upstream/` no cambia nada para quien la usa. Al
revisar un bump de Dependabot, comprueba que `listTools()` y `handleToolCall()` en
`internal/mcp/server.go`, junto con los métodos y el host en `internal/embalses/client.go`,
mantienen solo consultas de solo lectura y que `go.mod` sigue sin dependencias inesperadas.
