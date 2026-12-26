// Paquete all importa los modulos presentes en este binario.
//
// Para quitar un modulo: borra su carpeta (modules/<id>) y su linea
// de importacion aqui. ThowiShell compila y funciona sin el.
// Para anadir uno: crea modules/<id> registrandose en init() y
// anade su importacion a esta lista.
package all

import (
	_ "github.com/ThowiLabs/thowishell/modules/cloudflared"
	_ "github.com/ThowiLabs/thowishell/modules/rooms"
	_ "github.com/ThowiLabs/thowishell/modules/skills"
	_ "github.com/ThowiLabs/thowishell/modules/telegram"
)
